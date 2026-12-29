package osv

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/timing"
)

// maxQueryPages bounds the requests for one package's records. OSV splits
// its answer after about a thousand of them.
const maxQueryPages = 5

// Affecting returns the advisories that affect each of versions of one
// package, in their order. It asks for the package's records once, without a
// version, and judges their ranges here with compare. Name is in the form a
// Query takes, and an error means some of the records are missing.
func (c *Client) Affecting(ctx context.Context, eco, name string, versions []string, compare Compare) ([][]ecosystem.Advisory, error) {
	ctx, sp := timing.Start(ctx, timing.Phase, "osv.affecting", "")
	defer sp.End()
	records, err := c.packages.Get(ctx, eco+"\x00"+name, func(ctx context.Context, _ *[]*Vuln) ([]*Vuln, error) {
		records, err := c.queryPackage(ctx, eco, name)
		for _, v := range records {
			v.sortEvents(compare)
		}
		return records, err
	})
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*Vuln, len(records))
	for _, v := range records {
		byID[v.ID] = v
	}
	out := make([][]ecosystem.Advisory, len(versions))
	for i, version := range versions {
		q := Query{Ecosystem: eco, Name: name, Version: version}
		var ids []string
		for _, v := range records {
			if v.affects(q, compare) {
				ids = append(ids, v.ID)
			}
		}
		out[i] = advisoriesFor(q, ids, byID, compare)
	}
	return out, nil
}

// queryPackage fetches every record of a package (POST v1/query).
func (c *Client) queryPackage(ctx context.Context, eco, name string) ([]*Vuln, error) {
	var out []*Vuln
	token := ""
	for range maxQueryPages {
		query := map[string]any{"package": map[string]string{"ecosystem": eco, "name": name}}
		if token != "" {
			query["page_token"] = token
		}
		body, err := json.Marshal(query)
		if err != nil {
			return nil, err
		}
		answer, err := c.fetch.Do(ctx, fetch.Request{Method: http.MethodPost, URL: c.api + "v1/query", Body: body, Retry: true,
			Header: http.Header{"Accept": {"application/json"}, "Content-Type": {"application/json"}}})
		if err != nil {
			return nil, describe(err)
		}
		var page struct {
			Vulns         []*Vuln `json:"vulns"`
			NextPageToken string  `json:"next_page_token"`
		}
		if err := json.Unmarshal(answer.Body, &page); err != nil {
			return nil, fmt.Errorf("%s: unreadable answer", fetch.Host(c.api))
		}
		out = append(out, page.Vulns...)
		if token = page.NextPageToken; token == "" {
			return out, nil
		}
	}
	return nil, fmt.Errorf("%s: more than %d pages of advisories", fetch.Host(c.api), maxQueryPages)
}

// sortEvents puts each range's events in version order, which segments needs
// and a record need not have.
func (v *Vuln) sortEvents(compare Compare) {
	for _, a := range v.Affected {
		for _, r := range a.Ranges {
			if r.Type == "GIT" {
				continue
			}
			slices.SortStableFunc(r.Events, func(x, y Event) int {
				switch xFirst, yFirst := x.at() == "", y.at() == ""; {
				case xFirst && yFirst:
					return 0
				case xFirst:
					return -1
				case yFirst:
					return 1
				}
				order, _ := compare(x.at(), y.at())
				return order
			})
		}
	}
}

// at is the version e is about, or "" for one before every version.
func (e Event) at() string {
	at := cmp.Or(e.Introduced, e.Fixed, e.LastAffected, e.Limit)
	if e.Introduced != "" && unbounded(at) {
		return ""
	}
	return at
}

// affects reports whether v covers q's version: one of its ranges does, or
// it lists the version.
func (v *Vuln) affects(q Query, compare Compare) bool {
	if v.Withdrawn != "" {
		return false
	}
	for _, a := range v.Affected {
		if !a.of(q) {
			continue
		}
		if slices.Contains(a.Versions, q.Version) {
			return true
		}
		ranged := false
		for _, r := range a.Ranges {
			if r.Type == "GIT" {
				continue
			}
			ranged = true
			for _, seg := range segments(r.Events) {
				if seg.contains(q.Version, compare) {
					return true
				}
			}
		}
		// A list alone may spell the version another way, as 2.0 for 2.0.0.
		if !ranged && slices.ContainsFunc(a.Versions, func(listed string) bool {
			order, ok := compare(listed, q.Version)
			return ok && order == 0
		}) {
			return true
		}
	}
	return false
}
