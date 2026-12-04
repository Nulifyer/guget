package gomod

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/nulifyer/guget/internal/ecosystem"
)

var _ ecosystem.PackageManager = (*Adapter)(nil)

// Search looks query up as an exact module path: Go has no search service,
// and a module proxy answers only for a path it is given. The path goes
// through the same GOPROXY, GOPRIVATE, and GONOPROXY rules as Assess, so a
// private module is refused with the same reason and never reaches a proxy.
// A path the proxy does not know gives no result.
func (a *Adapter) Search(ctx context.Context, project ecosystem.Project, query string, limit int) ([]ecosystem.SearchResult, error) {
	path := strings.TrimSpace(query)
	if path == "" {
		return nil, nil
	}
	if err := module.CheckPath(path); err != nil {
		return nil, fmt.Errorf("Go has no package search service, so Guget looks up a full module path such as golang.org/x/text; %q is not one", path)
	}
	r, info, err := a.lookup(ctx, path)
	if errors.Is(err, errNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	latest := recommended(info, a.excludes([]ecosystem.Project{project})[project.Manifest][path])
	if latest == "" {
		return nil, nil
	}
	return []ecosystem.SearchResult{{Name: path, Latest: latest, Source: r.source, Deprecated: info.deprecated}}, nil
}

// lookup fetches what the proxy that serves path says about it, or says why
// guget does not ask: the same rule Assess follows.
func (a *Adapter) lookup(ctx context.Context, path string) (route, *moduleInfo, error) {
	r := a.env.route(path)
	if r.proxy == "" {
		return r, nil, fmt.Errorf("%s: %s", path, r.reason)
	}
	info, err := a.client.module(ctx, r.proxy, path)
	if err != nil {
		return r, nil, fmt.Errorf("%s: %w", path, err)
	}
	return r, info, nil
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
func (a *Adapter) Package(ctx context.Context, project ecosystem.Project, name string) (ecosystem.PackageInfo, error) {
	if err := module.CheckPath(name); err != nil {
		return ecosystem.PackageInfo{}, fmt.Errorf("%q is not a module path: %v", name, err)
	}
	r, info, err := a.lookup(ctx, name)
	if err != nil {
		return ecosystem.PackageInfo{}, err
	}
	excluded := a.excludes([]ecosystem.Project{project})[project.Manifest][name]
	out := ecosystem.PackageInfo{Name: name, Source: r.source, Deprecated: info.deprecated, Versions: []ecosystem.PublishedVersion{}}
	if isPublicProxy(r.proxy) {
		out.Repository = repositoryURL(name)
	}
	for i := len(info.versions) - 1; i >= 0; i-- {
		v := info.versions[i]
		if excluded[v] {
			continue
		}
		pv := ecosystem.PublishedVersion{Version: v, Prerelease: semver.Prerelease(v) != ""}
		if rt := retracted(v, info); rt != nil {
			pv.Deprecated = retractionText(rt)
		}
		out.Versions = append(out.Versions, pv)
	}

	sem := make(chan struct{}, maxInfoFetches)
	var wg sync.WaitGroup
	for i := range out.Versions {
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
			out.Versions[i].Published, _ = a.client.versionTime(ctx, r.proxy, name, out.Versions[i].Version)
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return ecosystem.PackageInfo{}, err
	}
	return out, nil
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

// Dependencies lists the requirements of version's go.mod, as the proxy
// serves it (@v/VERSION.mod). A requirement marked // indirect has Kind
// "indirect"; the others "require".
func (a *Adapter) Dependencies(ctx context.Context, _ ecosystem.Project, name, version string) ([]ecosystem.DeclaredDependency, error) {
	if err := module.Check(name, version); err != nil {
		return nil, err
	}
	r := a.env.route(name)
	if r.proxy == "" {
		return nil, fmt.Errorf("%s: %s", name, r.reason)
	}
	body, err := a.client.versionFile(ctx, r.proxy, name, version, "mod")
	if err != nil {
		return nil, fmt.Errorf("%s@%s: %w", name, version, describe(r.proxy, err))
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

// Registries lists the module proxies GOPROXY names, in the order the go
// command tries them with the public proxy first, then the direct route that
// GOPRIVATE or GONOPROXY sends private modules on. Credentials in a proxy
// URL are dropped; Authenticated says whether the URL or .netrc has them.
func (a *Adapter) Registries(ecosystem.Project) []ecosystem.Registry {
	var out []ecosystem.Registry
	proxyFrom := a.env.origin("GOPROXY")
	pattern, setting := a.env.privatePatterns()
	for i, entry := range proxyEntries(a.env.proxyList()) {
		scope := "all"
		if i > 0 {
			scope = "modules the entries before it do not serve"
		}
		if pattern != "" {
			scope += " except " + setting + "=" + pattern
		}
		reg := ecosystem.Registry{Scope: scope, ConfiguredIn: proxyFrom}
		switch u := proxyURL(entry); {
		case entry == "direct":
			reg.Name, reg.URL = "direct", "direct"
		case entry == "off":
			reg.Name, reg.URL, reg.Scope = "off", "off", "none: GOPROXY=off fetches nothing"
		case u != "":
			reg.URL = redact(u)
			reg.Public = isPublicProxy(u)
			reg.Authenticated = a.client.hasCredentials(u)
		default:
			reg.URL = redact(entry)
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
// the URL itself or from .netrc.
func (c *proxyClient) hasCredentials(proxy string) bool {
	u, err := url.Parse(proxy)
	if err != nil {
		return false
	}
	if u.User != nil {
		return true
	}
	c.netrcOnce.Do(func() { c.netrc = readNetrc(c.env.netrcPath()) })
	_, ok := c.netrc[u.Hostname()]
	return ok
}

// AddKinds is "require" for a go.mod: Go has no separate sections such as
// dev dependencies, and "// indirect" is the go command's to write. A
// go.work declares no requirements.
func (a *Adapter) AddKinds(project ecosystem.Project) []string {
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
