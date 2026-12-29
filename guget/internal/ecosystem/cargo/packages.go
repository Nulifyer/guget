package cargo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// maxAPIDoc bounds one web API answer.
const maxAPIDoc = 16 << 20

// indexConfig is a sparse index's config.json.
type indexConfig struct {
	DL  string `json:"dl"`
	API string `json:"api"`
	// AuthRequired says every request needs a credential, the index
	// included.
	AuthRequired bool `json:"auth-required"`
}

// defaultSource is the Source of a crate a project in dir would get with no
// registry key: crates.io, its replacement, or registry.default. It is
// where cargo search and cargo add look.
func (a *Adapter) defaultSource(dir string) string {
	return a.sourceFor(dir, &depEntry{registry: a.defaultRegistry(dir)})
}

// sourceOf is where project gets name from: the source of its declaration
// of that crate, or the default source when it declares none. A crate the
// project takes from a path or git repository has no registry, and its
// name is not sent to one: it may be private.
func (a *Adapter) sourceOf(project ecosystem.Project, name string) (string, error) {
	local := ""
	for _, d := range project.Dependencies {
		if !strings.EqualFold(d.Name, name) {
			continue
		}
		if d.Source != "" {
			return d.Source, nil
		}
		if r := d.Edit.Reason; r == "path dependency" || r == "git dependency" {
			local = r
		}
	}
	if local != "" {
		return "", fmt.Errorf("%s is a %s of %s, not a registry crate", name, local, project.Name)
	}
	return a.defaultSource(filepath.Dir(project.Manifest)), nil
}

// apiBase is the web API of a registry: crates.io's own for crates.io, or
// the api a registry's config.json names. It is empty when the registry has
// none, and then guget asks only its index.
func (a *Adapter) apiBase(ctx context.Context, info registryInfo) (string, error) {
	if info.cratesIO {
		return a.api, nil
	}
	cfg, err := a.indexConfigOf(ctx, info)
	if err != nil {
		var ce *credentialError
		if fetch.IsContext(err) || errors.As(err, &ce) {
			return "", err
		}
		return "", fmt.Errorf("%s: config.json unreadable: %s", info.label, reason(err))
	}
	if cfg.API == "" {
		return "", nil
	}
	return withSlash(cfg.API), nil
}

// apiGet fetches a web API document.
func (a *Adapter) apiGet(ctx context.Context, info registryInfo, base, path, auth string, out any) error {
	req := apiRequest(base, path, auth)
	body, err := fetch.Get(ctx, a.clientOf(info), a.apiDocs, req, func(resp *fetch.Response) ([]byte, error) { return resp.Body, nil })
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}

func apiRequest(base, path, auth string) fetch.Request {
	return fetch.Request{URL: base + path, Auth: auth, MaxBody: maxAPIDoc, Header: map[string][]string{"Accept": {"application/json"}}}
}

// yankMessage is the reason crates.io gives for yanking version of name,
// when its crate document has already been fetched; guget does not ask
// crates.io for it just for this.
func (a *Adapter) yankMessage(name, version string) string {
	body, ok := a.apiDocs.Peek(fetch.Key(apiRequest(a.api, crateDocPath(name), "")))
	if !ok {
		return ""
	}
	var doc struct {
		Versions []struct {
			Num         string `json:"num"`
			YankMessage string `json:"yank_message"`
		} `json:"versions"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return ""
	}
	for _, v := range doc.Versions {
		if v.Num == version {
			return strings.TrimSpace(v.YankMessage)
		}
	}
	return ""
}

func crateDocPath(name string) string { return "api/v1/crates/" + url.PathEscape(name) }

type apiCrate struct {
	Name             string `json:"name"`
	Description      string `json:"description"`
	MaxVersion       string `json:"max_version"`
	MaxStableVersion string `json:"max_stable_version"`
	Downloads        int64  `json:"downloads"`
	Homepage         string `json:"homepage"`
	Repository       string `json:"repository"`
	Documentation    string `json:"documentation"`
}

func (c apiCrate) latest() string {
	if c.MaxStableVersion != "" {
		return c.MaxStableVersion
	}
	return c.MaxVersion
}

// Search asks the registry cargo search would ask: crates.io, the source
// that replaces it, or the registry registry.default names. It uses the
// registry's web API when it has one, and otherwise looks query up as an
// exact crate name in the index. A crate name typed into a search of a
// private registry goes to that registry alone.
func (a *Adapter) Search(ctx context.Context, project ecosystem.Project, query string, limit int) ([]ecosystem.SearchResult, error) {
	return a.searchIn(ctx, a.defaultSource(filepath.Dir(project.Manifest)), query, limit)
}

// searchIn searches the registry whose Source is source.
func (a *Adapter) searchIn(ctx context.Context, source, query string, limit int) ([]ecosystem.SearchResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("search needs a query")
	}
	info := a.registryFor(source)
	if info.index == "" {
		return nil, errors.New(info.err)
	}
	base, err := a.apiBase(ctx, info)
	if err != nil {
		return nil, err
	}
	if base == "" {
		return a.searchIndex(ctx, info, source, query)
	}
	if limit <= 0 || limit > 100 {
		limit = 100 // crates.io's largest page
	}
	var doc struct {
		Crates []apiCrate `json:"crates"`
	}
	path := "api/v1/crates?q=" + url.QueryEscape(query) + "&per_page=" + strconv.Itoa(limit)
	auth, err := a.authFor(ctx, info)
	if err != nil {
		return nil, err
	}
	if err := a.apiGet(ctx, info, base, path, auth, &doc); err != nil {
		if fetch.IsContext(err) {
			return nil, err
		}
		return nil, fmt.Errorf("couldn't search %s: %s", registryName(info), reason(err))
	}
	out := make([]ecosystem.SearchResult, 0, len(doc.Crates))
	for _, c := range doc.Crates {
		if len(out) == limit {
			break
		}
		out = append(out, ecosystem.SearchResult{Name: c.Name, Description: c.Description, Latest: c.latest(), Downloads: c.Downloads, Source: source})
	}
	return out, nil
}

func registryName(info registryInfo) string {
	if info.cratesIO {
		return "crates.io"
	}
	return info.label
}

// searchIndex looks query up as an exact crate name, for a registry with no
// web API.
func (a *Adapter) searchIndex(ctx context.Context, info registryInfo, source, query string) ([]ecosystem.SearchResult, error) {
	if checkCrateName(query) != nil {
		return nil, nil
	}
	versions, err := a.crate(ctx, info, query)
	if errors.Is(err, errNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	name, latest := query, latestOf(versions)
	if len(versions) > 0 && versions[0].name != "" {
		name = versions[0].name
	}
	if latest == "" {
		return nil, nil // every version is yanked
	}
	return []ecosystem.SearchResult{{Name: name, Latest: latest, Source: source}}, nil
}

// latestOf is the newest version a new requirement would pick: the newest
// stable one that is not yanked, or the newest prerelease when there is no
// stable one, as cargo add chooses.
func latestOf(versions []indexVersion) string {
	var stable, pre *indexVersion
	for i := range versions {
		iv := &versions[i]
		if iv.yanked {
			continue
		}
		if len(iv.v.pre) == 0 {
			if stable == nil || compareVersions(iv.v, stable.v) > 0 {
				stable = iv
			}
		} else if pre == nil || compareVersions(iv.v, pre.v) > 0 {
			pre = iv
		}
	}
	switch {
	case stable != nil:
		return stable.raw
	case pre != nil:
		return pre.raw
	}
	return ""
}

// Package lists name's versions from the index of the registry project gets
// it from, newest first and without yanked ones, which cargo never picks
// for a new requirement, each judged against the workspace's rust-version
// as cargo add judges it. For a crates.io crate, the description, links,
// license, and publication dates come from crates.io's web API; a private
// registry's crate gets a description when the registry's web API finds it,
// and its name is never sent to crates.io.
func (a *Adapter) Package(ctx context.Context, project ecosystem.Project, name string) (ecosystem.PackageInfo, error) {
	source, err := a.sourceOf(project, name)
	if err != nil {
		return ecosystem.PackageInfo{}, err
	}
	return a.packageIn(ctx, project, source, name)
}

// packageIn describes name for project as the registry whose Source is
// source lists it.
func (a *Adapter) packageIn(ctx context.Context, project ecosystem.Project, source, name string) (ecosystem.PackageInfo, error) {
	info := a.registryFor(source)
	if info.index == "" {
		return ecosystem.PackageInfo{}, errors.New(info.err)
	}
	versions, err := a.crate(ctx, info, name)
	if err != nil {
		return ecosystem.PackageInfo{}, a.notFound(err, info, name)
	}
	out := ecosystem.PackageInfo{Name: name, Source: source, Versions: []ecosystem.PublishedVersion{}}
	sorted := append([]indexVersion(nil), versions...)
	sort.SliceStable(sorted, func(i, j int) bool { return compareVersions(sorted[i].v, sorted[j].v) > 0 })
	for _, iv := range sorted {
		if iv.name != "" {
			out.Name = iv.name
		}
		if iv.yanked {
			out.LeftOut = append(out.LeftOut, ecosystem.PublishedVersion{Version: iv.raw, Published: iv.pubtime, Prerelease: len(iv.v.pre) > 0, Deprecated: "yanked"})
			continue
		}
		out.Versions = append(out.Versions, ecosystem.PublishedVersion{Version: iv.raw, Published: iv.pubtime, Prerelease: len(iv.v.pre) > 0})
	}
	if rust := a.rustVersionsOf(project); len(rust) > 0 {
		// cargo add refuses rather than fall back to a version that does
		// not fit.
		out.Versions = withRustCompat(out.Versions, versions, rust, func(string) bool { return false })
	}

	base, err := a.apiBase(ctx, info)
	if err != nil {
		if fetch.IsContext(err) {
			return ecosystem.PackageInfo{}, err
		}
		return out, nil // the versions stand without the description
	}
	switch {
	case base == "":
	case info.cratesIO:
		var doc struct {
			Crate    apiCrate `json:"crate"`
			Versions []struct {
				Num       string    `json:"num"`
				License   string    `json:"license"`
				CreatedAt time.Time `json:"created_at"`
				Yanked    bool      `json:"yanked"`
			} `json:"versions"`
		}
		if err := a.apiGet(ctx, info, base, crateDocPath(name), "", &doc); err != nil {
			if fetch.IsContext(err) {
				return ecosystem.PackageInfo{}, err
			}
			return out, nil
		}
		out.Description = strings.TrimSpace(doc.Crate.Description)
		out.Repository = doc.Crate.Repository
		if doc.Crate.Homepage != doc.Crate.Repository {
			out.Homepage = doc.Crate.Homepage
		}
		published, license := map[string]time.Time{}, map[string]string{}
		for _, v := range doc.Versions {
			published[v.Num], license[v.Num] = v.CreatedAt, v.License
		}
		// The license is the newest listed version's: licenses change
		// between versions, and the newest is what a new install gets.
		for i := range out.Versions {
			if t, ok := published[out.Versions[i].Version]; ok && out.Versions[i].Published.IsZero() {
				out.Versions[i].Published = t
			}
			if out.License == "" {
				out.License = license[out.Versions[i].Version]
			}
		}
	default:
		var doc struct {
			Crates []apiCrate `json:"crates"`
		}
		path := "api/v1/crates?q=" + url.QueryEscape(name) + "&per_page=10"
		auth, err := a.authFor(ctx, info)
		if err != nil {
			if fetch.IsContext(err) {
				return ecosystem.PackageInfo{}, err
			}
			return out, nil
		}
		if err := a.apiGet(ctx, info, base, path, auth, &doc); err != nil {
			if fetch.IsContext(err) {
				return ecosystem.PackageInfo{}, err
			}
			return out, nil
		}
		for _, c := range doc.Crates {
			if strings.EqualFold(c.Name, name) {
				out.Description = strings.TrimSpace(c.Description)
				out.Repository = c.Repository
				break
			}
		}
	}
	return out, nil
}

// notFound words an index failure for one crate.
func (a *Adapter) notFound(err error, info registryInfo, name string) error {
	if errors.Is(err, errNotFound) {
		return ecosystem.NotFound(fmt.Sprintf("no crate named %s in %s", name, registryName(info)))
	}
	return err
}

// Dependencies lists what version of name declares, from the index line of
// that version: each dependency under its real crate name, its table in
// Cargo's words, and its target and optional flag in Condition.
func (a *Adapter) Dependencies(ctx context.Context, project ecosystem.Project, name, ver string) ([]ecosystem.DeclaredDependency, error) {
	source, err := a.sourceOf(project, name)
	if err != nil {
		return nil, err
	}
	info := a.registryFor(source)
	if info.index == "" {
		return nil, errors.New(info.err)
	}
	want, err := parseVersion(ver)
	if err != nil {
		return nil, fmt.Errorf("%q is not a version: %w", ver, err)
	}
	versions, err := a.crate(ctx, info, name)
	if err != nil {
		return nil, a.notFound(err, info, name)
	}
	match := -1
	for i, iv := range versions {
		if iv.raw == ver {
			match = i
			break
		}
		if match < 0 && compareVersions(iv.v, want) == 0 {
			match = i // the same version with other build metadata
		}
	}
	if match >= 0 {
		iv := versions[match]
		out := make([]ecosystem.DeclaredDependency, 0, len(iv.deps))
		for _, d := range iv.deps {
			dd := ecosystem.DeclaredDependency{Name: d.Name, Spec: d.Req, Kind: depKind(d.Kind)}
			if d.Package != "" {
				dd.Name = d.Package
			}
			var cond []string
			if d.Target != "" {
				cond = append(cond, d.Target)
			}
			if d.Optional {
				cond = append(cond, "optional")
			}
			dd.Condition = strings.Join(cond, ", ")
			out = append(out, dd)
		}
		return out, nil
	}
	return nil, fmt.Errorf("%s has no version %s in %s", name, ver, registryName(info))
}

// depKind is an index dependency kind in Cargo.toml's words.
func depKind(kind string) string {
	switch kind {
	case "dev":
		return "dev-dependencies"
	case "build":
		return "build-dependencies"
	}
	return "dependencies"
}
