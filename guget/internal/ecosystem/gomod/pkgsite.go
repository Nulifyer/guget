package gomod

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// PkgSite is pkg.go.dev, whose JSON API (https://pkg.go.dev/v1/api) answers
// searches and names a public module's license and repository.
const PkgSite = "https://pkg.go.dev"

// maxSearchLimit is the most results guget asks pkg.go.dev for at once.
const maxSearchLimit = 100

// pkgsiteResult is one package a pkg.go.dev search found.
type pkgsiteResult struct {
	PackagePath      string `json:"packagePath"`
	ModulePath       string `json:"modulePath"`
	Version          string `json:"version"`
	Synopsis         string `json:"synopsis"`
	ImportedByCounts struct {
		Packages int64 `json:"packages"`
		Modules  int64 `json:"modules"`
	} `json:"importedByCounts"`
}

// pkgsiteModule is what pkg.go.dev's /v1/module says about a module.
type pkgsiteModule struct {
	Path              string `json:"path"`
	Version           string `json:"version"`
	RepoURL           string `json:"repoUrl"`
	Deprecated        bool   `json:"deprecated"`
	DeprecationReason string `json:"deprecationReason"`
	Licenses          []struct {
		Types []string `json:"types"`
	} `json:"licenses"`
}

// pkgsiteGet fetches one pkg.go.dev API document, once per cacheTTL.
func (c *proxyClient) pkgsiteGet(ctx context.Context, route string, query url.Values) ([]byte, error) {
	target := c.pkgsiteURL + route
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	r := fetch.Request{URL: target}
	return c.pkgsite.Get(ctx, fetch.Key(r), func(ctx context.Context, _ *[]byte) ([]byte, error) {
		resp, err := c.fetch.Do(ctx, r)
		if err != nil {
			return nil, err
		}
		return resp.Body, nil
	})
}

// search asks pkg.go.dev for packages matching query, best match first. The
// caller has checked that query may leave this machine.
func (c *proxyClient) search(ctx context.Context, query string, limit int) ([]pkgsiteResult, error) {
	q := url.Values{"q": {query}, "limit": {strconv.Itoa(limit)}}
	body, err := c.pkgsiteGet(ctx, "/v1/search", q)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Items []pkgsiteResult `json:"items"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("pkg.go.dev search: %v", err)
	}
	return doc.Items, nil
}

// moduleDetails asks pkg.go.dev about the latest version of a public module.
func (c *proxyClient) moduleDetails(ctx context.Context, path string) (pkgsiteModule, error) {
	var out pkgsiteModule
	body, err := c.pkgsiteGet(ctx, "/v1/module/"+path, url.Values{"licenses": {"true"}})
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return out, fmt.Errorf("pkg.go.dev module: %v", err)
	}
	return out, nil
}

// license names the license types pkg.go.dev detected, as its module page
// lists them ("Apache-2.0, MIT").
func (m pkgsiteModule) license() string {
	var types []string
	seen := map[string]bool{}
	for _, l := range m.Licenses {
		for _, t := range l.Types {
			if t != "" && !seen[t] {
				seen[t] = true
				types = append(types, t)
			}
		}
	}
	return strings.Join(types, ", ")
}
