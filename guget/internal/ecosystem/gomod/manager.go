package gomod

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/nulifyer/guget/internal/ecosystem"
)

var _ ecosystem.PackageManager = (*Adapter)(nil)

// defaultSearchLimit is how many results Search returns when limit is not
// positive.
const defaultSearchLimit = 20

// Search asks pkg.go.dev's search API (https://pkg.go.dev/v1/api) for
// modules matching query, best match first, one result per module, with the
// synopsis of its best-matching package. When query is itself a module
// path, the module proxies are asked for it first, and it leads the results.
//
// A query reaches pkg.go.dev only under the rule that lets a module path
// reach OSV: it matches none of GOPRIVATE, GONOSUMDB, and GONOPROXY, and
// GOSUMDB names sum.golang.org or GOPROXY starts with the public proxy; and
// GOPROXY is not off. Any other query is looked up as an exact module path
// through the proxies the go command would use for it, under the same rules
// as Assess, or refused when it is not a module path. Results whose path
// matches those settings are left out, since the go command would fetch
// such a path elsewhere.
func (a *Adapter) Search(ctx context.Context, project ecosystem.Project, query string, limit int) ([]ecosystem.SearchResult, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	a.siteAnswered.Delete(q)
	isPath := module.CheckPath(q) == nil
	r := a.env.route(q)
	if r.source == SourceOff || !a.env.public(q, r.first()) {
		if !isPath {
			why := "GOPROXY=off"
			if r.source != SourceOff {
				why = a.env.notPublicReason(q, r.first())
			}
			return nil, fmt.Errorf("guget does not send %q to pkg.go.dev (%s); look up a full module path such as golang.org/x/text", q, why)
		}
		return a.exactSearch(ctx, project, q)
	}
	var out []ecosystem.SearchResult
	var exactErr error
	if isPath {
		out, exactErr = a.exactSearch(ctx, project, q)
	}
	found, err := a.client.search(ctx, q, min(2*limit, maxSearchLimit))
	if err != nil {
		if len(out) > 0 {
			return out, nil
		}
		if exactErr != nil {
			return nil, exactErr
		}
		return nil, fmt.Errorf("pkg.go.dev search: %w", err)
	}
	a.siteAnswered.Store(q, true)
	seen := map[string]bool{}
	for _, r := range out {
		seen[r.Name] = true
	}
	for _, r := range found {
		if len(out) >= limit {
			break
		}
		if seen[r.ModulePath] || module.CheckPath(r.ModulePath) != nil || a.env.privateSetting(r.ModulePath) != "" {
			continue
		}
		seen[r.ModulePath] = true
		out = append(out, ecosystem.SearchResult{Name: r.ModulePath, Description: r.Synopsis, Latest: r.Version, Source: a.client.pkgsiteURL})
	}
	return out, nil
}

// SearchNote is the line search output adds when pkg.go.dev answered the last
// Search for query and GOPROXY's first entry is not the public proxy: the
// versions are pkg.go.dev's, which follows the public proxy, so a company
// proxy may serve other ones. Empty when GOPROXY starts with the public proxy,
// or only the proxies answered. The proxy is named by host, never with its
// credentials.
func (a *Adapter) SearchNote(query string) string {
	if _, answered := a.siteAnswered.Load(strings.TrimSpace(query)); !answered {
		return ""
	}
	specs, err := parseProxyList(a.env.proxyList())
	if err != nil || len(specs) == 0 {
		return ""
	}
	switch first := specs[0]; {
	case first.url == "off", isPublicProxy(first.url):
		return ""
	case first.url == "direct":
		return "versions from pkg.go.dev, not GOPROXY (direct)"
	default:
		return "versions from pkg.go.dev, not GOPROXY (" + proxyHost(first.url) + ")"
	}
}

// exactSearch looks path up as a module path through the proxies that serve
// it. A path no proxy has gives no result.
func (a *Adapter) exactSearch(ctx context.Context, project ecosystem.Project, path string) ([]ecosystem.SearchResult, error) {
	proxy, info, err := a.lookup(ctx, project, path)
	if errors.Is(err, errNotFound) && !errors.Is(err, errDirect) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	latest := recommended(info, a.excludes([]ecosystem.Project{project})[project.Manifest][path])
	if latest == "" {
		return nil, nil
	}
	return []ecosystem.SearchResult{{Name: path, Latest: latest, Source: sourceOf(proxy, info), Deprecated: info.deprecated}}, nil
}

// lookup fetches what the first proxy that has path says about it, walking
// GOPROXY as Assess does, or says why guget does not ask. It returns the
// proxy that answered.
//
// With GUGET_GO_LIST=1, a module the go command would fetch from its
// repository is looked up there instead; the proxy is then "".
func (a *Adapter) lookup(ctx context.Context, project ecosystem.Project, path string) (string, *moduleInfo, error) {
	r := a.env.route(path)
	proxy, info, err := a.client.lookupModule(ctx, r, path)
	if err != nil && a.needsDirect(r, err) {
		proxy = ""
		info, err = a.directModule(ctx, path)
	}
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", path, err)
	}
	return proxy, info, nil
}

// recommended is the version `go get path@latest` picks: the highest
// release that is neither retracted nor excluded, preferring versions with a
// go.mod over +incompatible ones, then the highest such prerelease, and
// failing those the highest version at all.
func recommended(info *moduleInfo, excluded map[string]bool) string {
	var allowed []string
	for _, v := range info.versions {
		if !excluded[v] && retracted(v, info) == nil {
			allowed = append(allowed, v)
		}
	}
	if v := latestVersion(allowed); v != "" {
		return v
	}
	return latestVersion(info.versions)
}

// maxInfoFetches bounds the .info requests Package makes at once.
const maxInfoFetches = 8

// Package lists the versions of a module path, newest first, with the times
// their .info documents give. Versions retracted by the module's latest
// go.mod stay, marked Deprecated with the rationale; versions the project's
// go.mod excludes are left out, since the go command will not select them.
// Pseudo-versions are left out unless the module has no tagged version, when
// the one @latest names is what `go get` would pick. Versions of another
// major version's path (/v2) are not versions of this module.
//
// For a public module, License and Repository come from pkg.go.dev's
// /v1/module; Repository is the code host's repository for a path on one,
// and otherwise pkg.go.dev's, or the Origin URL of the newest version's .info
// for a vanity path pkg.go.dev does not know.
func (a *Adapter) Package(ctx context.Context, project ecosystem.Project, name string) (ecosystem.PackageInfo, error) {
	if err := module.CheckPath(name); err != nil {
		return ecosystem.PackageInfo{}, fmt.Errorf("%q is not a module path: %v", name, err)
	}
	proxy, info, err := a.lookup(ctx, project, name)
	if errors.Is(err, errNotFound) && !errors.Is(err, errDirect) {
		return ecosystem.PackageInfo{}, ecosystem.NotFound(err.Error())
	}
	if err != nil {
		return ecosystem.PackageInfo{}, err
	}
	excluded := a.excludes([]ecosystem.Project{project})[project.Manifest][name]
	out := ecosystem.PackageInfo{Name: name, Source: sourceOf(proxy, info), Deprecated: info.deprecated, Versions: []ecosystem.PublishedVersion{}}
	public := a.env.public(name, proxy)
	var details pkgsiteModule
	var detailsDone sync.WaitGroup
	if public {
		detailsDone.Add(1)
		go func() {
			defer detailsDone.Done()
			// pkg.go.dev's answer only adds detail; without it the versions
			// still stand.
			details, _ = a.client.moduleDetails(ctx, name)
		}()
	}
	for i := len(info.versions) - 1; i >= 0; i-- {
		v := info.versions[i]
		if excluded[v] {
			out.LeftOut = append(out.LeftOut, ecosystem.PublishedVersion{Version: v, Prerelease: semver.Prerelease(v) != ""})
			continue
		}
		pv := ecosystem.PublishedVersion{Version: v, Prerelease: semver.Prerelease(v) != ""}
		if rt := retracted(v, info); rt != nil {
			pv.Deprecated = retractionText(rt)
		}
		out.Versions = append(out.Versions, pv)
	}

	origins := make([]string, len(out.Versions))
	sem := make(chan struct{}, maxInfoFetches)
	var wg sync.WaitGroup
	for i := range out.Versions {
		if proxy == "" {
			break // the go command answered: no .info to read
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			// A version without .info still lists; it has no time.
			var when time.Time
			when, origins[i], _ = a.client.versionInfo(ctx, proxy, name, out.Versions[i].Version)
			out.Versions[i].Published = when
		}()
	}
	wg.Wait()
	detailsDone.Wait()
	if err := ctx.Err(); err != nil {
		return ecosystem.PackageInfo{}, err
	}
	if public {
		out.License = details.license()
		out.Repository = firstOf(repositoryURL(name), httpsURL(details.RepoURL), firstOf(origins...))
	}
	if usable := slices.DeleteFunc(slices.Clone(out.Versions), func(pv ecosystem.PublishedVersion) bool { return pv.Deprecated != "" }); len(usable) > 0 &&
		!slices.ContainsFunc(usable, func(pv ecosystem.PublishedVersion) bool { return !pv.Prerelease }) {
		// go get takes a prerelease only of a module with no release: its
		// newest one, or with no tags the newest commit's pseudo-version.
		out.Recommended = usable[0].Version
	}
	return out, nil
}

// AssessAdd judges info's versions as Assess does for a requirement the
// project has: by the go lines of as few go.mod files (probeGoLines), from
// the newest release down. Retracted versions are Unlisted, and so are
// +incompatible ones where `go get` leaves them out.
func (a *Adapter) AssessAdd(ctx context.Context, project ecosystem.Project, name, _ string, info ecosystem.PackageInfo) []ecosystem.PublishedVersion {
	proxy, module, err := a.lookup(ctx, project, name)
	if err != nil {
		return info.Versions
	}
	legacy := module.legacy
	if proxy != "" {
		legacy = a.legacyLatest(ctx, proxy, name, module)
	}
	compatible := slices.ContainsFunc(module.versions, func(v string) bool { return semver.Build(v) != "+incompatible" })
	out := slices.Clone(info.Versions)
	var releases []string
	for i := range out {
		pv := &out[i]
		if retracted(pv.Version, module) != nil || semver.Build(pv.Version) == "+incompatible" && compatible && !legacy {
			pv.Unlisted = true
		} else if !pv.Prerelease {
			releases = append(releases, pv.Version)
		}
	}
	if len(releases) == 0 && info.Recommended != "" {
		releases = []string{info.Recommended}
	}
	limit := a.modSettings([]ecosystem.Project{project})[project.Manifest].goLimit
	if proxy == "" || limit == "" || len(releases) == 0 {
		return out
	}
	newest, found := a.probeGoLines(ctx, proxy, name, releases, limit)
	compat := a.goLineCompat(proxy, name, limit, func(v string) bool {
		return newest != releases[0] && (!found || semver.Compare(v, newest) > 0)
	})
	for i := range out {
		out[i].Compat = compat(out[i].Version)
	}
	return out
}

// httpsURL is u when it is an https URL without credentials, else "".
func httpsURL(u string) string {
	parsed, err := url.Parse(u)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Host == "" {
		return ""
	}
	return u
}

// repositoryURL is the source repository of a module on a code host whose
// repository is the first three path elements, or "" for any other path.
func repositoryURL(path string) string {
	parts := strings.Split(path, "/")
	switch parts[0] {
	case "github.com", "gitlab.com", "bitbucket.org", "codeberg.org":
	default:
		return ""
	}
	if len(parts) < 3 {
		return ""
	}
	return "https://" + strings.Join(parts[:3], "/")
}

// Dependencies lists the requirements of version's go.mod, as the first
// proxy that has it serves it (@v/VERSION.mod). A requirement marked //
// indirect has Kind "indirect"; the others "require".
func (a *Adapter) Dependencies(ctx context.Context, _ ecosystem.Project, name, version string) ([]ecosystem.DeclaredDependency, error) {
	if err := module.Check(name, version); err != nil {
		return nil, err
	}
	var body []byte
	_, err := a.client.try(ctx, a.env.route(name), func(proxy string) error {
		var err error
		if body, err = a.client.versionFile(ctx, proxy, name, version, "mod"); err != nil {
			return describe(proxy, err)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("%s@%s: %w", name, version, err)
	}
	f, err := modfile.ParseLax(name+"@"+version+"/go.mod", body, nil)
	if err != nil {
		return nil, fmt.Errorf("%s@%s: go.mod: %w", name, version, err)
	}
	out := []ecosystem.DeclaredDependency{}
	for _, req := range f.Require {
		kind := KindRequire
		if req.Indirect {
			kind = KindIndirect
		}
		out = append(out, ecosystem.DeclaredDependency{Name: req.Mod.Path, Spec: req.Mod.Version, Kind: kind})
	}
	return out, nil
}

// Registries lists the GOPROXY entries the go command walks, in its order
// with the public proxy first, then the direct route that GOPRIVATE or
// GONOPROXY sends private modules on. Credentials in a proxy URL are
// dropped. Authenticated says whether requests to the proxy carry
// credentials: from the URL itself, or from GOAUTH (.netrc by default) for
// an https proxy, as the go command sends them.
func (a *Adapter) Registries(ecosystem.Project) []ecosystem.Registry {
	var out []ecosystem.Registry
	proxyFrom := a.env.origin("GOPROXY")
	pattern, setting := a.env.noProxyPatterns()
	specs, err := parseProxyList(a.env.proxyList())
	if err != nil {
		out = append(out, ecosystem.Registry{URL: redact(a.env.proxyList()), Scope: "none: " + err.Error(), ConfiguredIn: proxyFrom})
	}
	for i, spec := range specs {
		scope := "all"
		if i > 0 {
			scope = "modules the entries before it do not serve"
		}
		if pattern != "" {
			scope += " except " + setting + "=" + pattern
		}
		reg := ecosystem.Registry{Scope: scope, ConfiguredIn: proxyFrom}
		switch spec.url {
		case "direct":
			reg.Name, reg.URL = "direct", "direct"
		case "off":
			reg.Name, reg.URL, reg.Scope = "off", "off", "none: GOPROXY=off fetches nothing"
		default:
			reg.URL = redact(spec.url)
			reg.Public = isPublicProxy(spec.url)
			reg.Authenticated = a.client.hasCredentials(spec.url)
		}
		out = append(out, reg)
	}
	if pattern != "" {
		out = append(out, ecosystem.Registry{
			Name: "direct", URL: "direct", Scope: setting + "=" + pattern, ConfiguredIn: a.env.origin(setting),
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Public && !out[j].Public })
	return out
}

// hasCredentials reports whether requests to proxy carry credentials: in
// the URL itself, or from GOAUTH. Finding out may run the GOAUTH commands,
// as the go command does before its first request.
func (c *proxyClient) hasCredentials(proxy string) bool {
	u, err := url.Parse(proxy)
	if err != nil {
		return false
	}
	if u.User != nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), authTimeout)
	defer cancel()
	return c.auth.usable(ctx, proxy)
}

// addKinds is "require" for a go.mod: Go has no separate sections such as
// dev dependencies, and "// indirect" is the go command's to write. A
// go.work declares no requirements.
// AddPlaces are addKinds in project's go.mod.
func (a *Adapter) AddPlaces(project ecosystem.Project) []ecosystem.AddPlace {
	return ecosystem.PlacesIn(project.Manifest, a.addKinds(project)...)
}

func (a *Adapter) addKinds(project ecosystem.Project) []string {
	if filepath.Base(project.Manifest) != "go.mod" {
		return nil
	}
	return []string{KindRequire}
}

// retractionText describes a retract directive.
func retractionText(r *modfile.Retract) string {
	if r.Rationale == "" {
		return "retracted by the module author"
	}
	return "retracted: " + strings.ReplaceAll(r.Rationale, "\n", " ")
}
