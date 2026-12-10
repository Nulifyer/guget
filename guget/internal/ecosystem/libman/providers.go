package libman

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// The URLs LibMan itself uses, from Microsoft.Web.LibraryManager 3.0:
// cdnjs's API for versions, jsDelivr's data API for jsDelivr's versions,
// and the npm registry's search for jsDelivr and unpkg, which serve npm
// packages.
const (
	// JsDelivrAPI is jsDelivr's data API.
	JsDelivrAPI = "https://data.jsdelivr.com/"
	// NPMSearchAPI is the npm registry whose search LibMan uses.
	NPMSearchAPI = "https://registry.npmjs.org/"
)

// cdnjsFields are the fields guget asks cdnjs for about one library: the
// version list and where cdnjs gets the library from for Assess, and the
// description for Package, in one request.
const cdnjsFields = "name,description,version,versions,homepage,repository,license,author,autoupdate"

// cdnjsDoc is what cdnjs says about one library.
type cdnjsDoc struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Version     string          `json:"version"`
	Versions    []string        `json:"versions"`
	Homepage    string          `json:"homepage"`
	Repository  json.RawMessage `json:"repository"`
	License     json.RawMessage `json:"license"`
	Author      json.RawMessage `json:"author"`
	// Autoupdate is where cdnjs takes new versions from:
	// {"source": "npm", "target": "<npm package>"} or a git repository.
	Autoupdate json.RawMessage `json:"autoupdate"`
}

// npmName is the npm package cdnjs publishes the library from, or "" when
// cdnjs takes it from somewhere else (a git repository).
func (d cdnjsDoc) npmName() string {
	var au struct {
		Source string `json:"source"`
		Target string `json:"target"`
	}
	if json.Unmarshal(d.Autoupdate, &au) != nil || au.Source != "npm" {
		return ""
	}
	return strings.TrimSpace(au.Target)
}

// jsdelivrDoc is what jsDelivr's data API says about one package: dist-tags
// and versions, newest first. Versions are strings in the v1 API LibMan
// uses; objects with a version field are accepted too.
type jsdelivrDoc struct {
	Tags     map[string]string `json:"tags"`
	Versions []json.RawMessage `json:"versions"`
}

func (d jsdelivrDoc) versionList() []string {
	out := make([]string, 0, len(d.Versions))
	for _, raw := range d.Versions {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			out = append(out, s)
			continue
		}
		var obj struct {
			Version string `json:"version"`
		}
		if json.Unmarshal(raw, &obj) == nil && obj.Version != "" {
			out = append(out, obj.Version)
		}
	}
	return out
}

// lookupJsDelivr asks jsDelivr for the versions of name: an npm package, or
// a GitHub repository written "gh/owner/repo".
func (a *Adapter) lookupJsDelivr(ctx context.Context, name string) (jsdelivrDoc, error) {
	path := "v1/package/npm/" + escapeName(name)
	if repo, ok := strings.CutPrefix(name, "gh/"); ok {
		path = "v1/package/gh/" + escapeName(repo)
	}
	doc, err := fetch.Get(ctx, a.fetch, a.jsdelivr, fetch.Request{URL: a.jsdelivrAPI + path}, func(resp *fetch.Response) (jsdelivrDoc, error) {
		var doc jsdelivrDoc
		err := json.Unmarshal(resp.Body, &doc)
		return doc, err
	})
	if err != nil && !fetch.IsContext(err) {
		if repo, ok := strings.CutPrefix(name, "gh/"); ok {
			return doc, ghProblem(repo, err)
		}
		return doc, fmt.Errorf("jsDelivr %s: %w", name, err)
	}
	return doc, err
}

// ghProblem words a failure to list a GitHub repository's tags. jsDelivr
// serves only public repositories, and answers for one it cannot find
// (missing, or private) with 404, or with 500 "Couldn't fetch versions":
// that is not found, not a fault to retry.
func ghProblem(repo string, err error) error {
	if code := fetch.StatusCode(err); code == http.StatusNotFound || code == http.StatusInternalServerError || code == http.StatusBadGateway {
		return fmt.Errorf("jsDelivr has no GitHub repository %s (it answered %d); it serves only public repositories, so the name is wrong or the repository is private", repo, code)
	}
	if fetch.IsContext(err) {
		return err
	}
	return fmt.Errorf("jsDelivr gh/%s: %w", repo, err)
}

// escapeName escapes each path segment of a library name, keeping the
// slash of a scoped name as jsDelivr's and unpkg's URLs do.
func escapeName(name string) string {
	parts := strings.Split(name, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// searchCdnjs runs cdnjs's search.
func (a *Adapter) searchCdnjs(ctx context.Context, query string, limit int) ([]ecosystem.SearchResult, error) {
	q := url.Values{"search": {query}, "fields": {"name,description,version"}, "limit": {strconv.Itoa(limit)}}
	resp, err := a.fetch.Do(ctx, fetch.Request{URL: a.cdnjsAPI + "libraries?" + q.Encode()})
	if err != nil {
		if fetch.IsContext(err) {
			return nil, err
		}
		return nil, fmt.Errorf("cdnjs search: %w", err)
	}
	var body struct {
		Results []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Version     string `json:"version"`
		} `json:"results"`
	}
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		return nil, fmt.Errorf("cdnjs search: %w", err)
	}
	out := make([]ecosystem.SearchResult, 0, len(body.Results))
	for _, r := range body.Results {
		out = append(out, ecosystem.SearchResult{Name: r.Name, Description: r.Description, Latest: r.Version, Source: a.cdnjsAPI})
	}
	return out, nil
}

// searchNPM runs the npm registry's search, which LibMan uses for jsDelivr
// and unpkg.
func (a *Adapter) searchNPM(ctx context.Context, query string, limit int) ([]ecosystem.SearchResult, error) {
	q := url.Values{"text": {query}, "size": {strconv.Itoa(min(limit, 250))}}
	resp, err := a.fetch.Do(ctx, fetch.Request{URL: a.npmSearchAPI + "-/v1/search?" + q.Encode()})
	if err != nil {
		if fetch.IsContext(err) {
			return nil, err
		}
		return nil, fmt.Errorf("npm search: %w", err)
	}
	var body struct {
		Objects []struct {
			Package struct {
				Name        string `json:"name"`
				Version     string `json:"version"`
				Description string `json:"description"`
			} `json:"package"`
			Downloads struct {
				Monthly int64 `json:"monthly"`
			} `json:"downloads"`
		} `json:"objects"`
	}
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		return nil, fmt.Errorf("npm search: %w", err)
	}
	out := make([]ecosystem.SearchResult, 0, len(body.Objects))
	for _, o := range body.Objects {
		out = append(out, ecosystem.SearchResult{Name: o.Package.Name, Description: o.Package.Description,
			Latest: o.Package.Version, Downloads: o.Downloads.Monthly, Source: a.npmSearchAPI})
	}
	return out, nil
}

// publishedVersions lists versions newest first under node-semver, marking
// prereleases. Versions node-semver cannot read (cdnjs has "1.2.3.4" and
// "2.1") follow the rest in the order the provider gave.
func publishedVersions(versions []string, deprecated map[string]string, published map[string]time.Time) []ecosystem.PublishedVersion {
	type parsed struct {
		raw string
		v   npmsemver.Version
		ok  bool
	}
	list := make([]parsed, 0, len(versions))
	seen := map[string]bool{}
	for _, raw := range versions {
		if raw == "" || seen[raw] {
			continue
		}
		seen[raw] = true
		v, err := npmsemver.Parse(raw)
		list = append(list, parsed{raw, v, err == nil})
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].ok != list[j].ok {
			return list[i].ok
		}
		return list[i].ok && npmsemver.Compare(list[i].v, list[j].v) > 0
	})
	out := make([]ecosystem.PublishedVersion, 0, len(list))
	for _, p := range list {
		out = append(out, ecosystem.PublishedVersion{Version: p.raw, Prerelease: p.ok && p.v.IsPrerelease(),
			Deprecated: deprecated[p.raw], Published: published[p.raw]})
	}
	return out
}

// repositoryURL turns a package.json-style repository (a string or
// {"type", "url"}) into a browsable https URL.
func repositoryURL(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		var obj struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(raw, &obj) != nil {
			return ""
		}
		s = obj.URL
	}
	s = strings.TrimSpace(s)
	if repo, ok := strings.CutPrefix(s, "github:"); ok {
		s = "https://github.com/" + repo
	} else if !strings.Contains(s, ":") && strings.Count(s, "/") == 1 {
		s = "https://github.com/" + s // "owner/repo" shorthand
	}
	s = strings.TrimPrefix(s, "git+")
	if rest, ok := strings.CutPrefix(s, "git://"); ok {
		s = "https://" + rest
	}
	if rest, ok := strings.CutPrefix(s, "git@github.com:"); ok {
		s = "https://github.com/" + rest
	}
	if rest, ok := strings.CutPrefix(s, "ssh://git@"); ok {
		s = "https://" + rest
	}
	s = strings.TrimSuffix(s, ".git")
	if !strings.HasPrefix(s, "https://") && !strings.HasPrefix(s, "http://") {
		return ""
	}
	return s
}

// nameOrString reads a license or author given as a string, as
// {"name": ...} or {"type": ...}, or as a list of those.
func nameOrString(raw json.RawMessage) []string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s == "" {
			return nil
		}
		return []string{s}
	}
	var obj struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		switch {
		case obj.Name != "":
			return []string{obj.Name}
		case obj.Type != "":
			return []string{obj.Type}
		}
		return nil
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return nil
	}
	var out []string
	for _, item := range list {
		out = append(out, nameOrString(item)...)
	}
	return out
}
