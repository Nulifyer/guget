// Package osv asks the OSV database (https://osv.dev) which known
// vulnerabilities affect package versions. One batch query covers every
// dependency of a workspace; the records it names are fetched once each and
// kept for the life of the client. Affecting asks about one package instead,
// for all of its versions.
//
// OSV aggregates GitHub advisories, the Go vulnerability database, RustSec,
// PyPA, and others, so the same vulnerability can come back under several
// IDs that alias each other. A query's results are grouped by alias, and each
// group is reported once, preferring the GitHub advisory, which carries a
// severity. Withdrawn records are left out, and RustSec's informational
// advisories (unmaintained, unsound, notice) are reported as such rather than
// as vulnerabilities.
package osv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/timing"
)

// DefaultAPI is OSV's public API.
const DefaultAPI = "https://api.osv.dev/"

// OSV's names for the ecosystems guget queries.
const (
	EcosystemNPM    = "npm"
	EcosystemGo     = "Go"
	EcosystemCargo  = "crates.io"
	EcosystemPyPI   = "PyPI"
	EcosystemMaven  = "Maven"
	EcosystemNuGet  = "NuGet"
	batchLimit      = 1000 // OSV accepts at most 1000 queries per batch
	fetchWorkers    = 8
	queryCacheTTL   = 30 * time.Minute
	maxResponseSize = 32 << 20
)

// Query asks about one package version. Name is in the ecosystem's own form:
// a Go module path, a Maven group:artifact, a PyPI project name.
type Query struct {
	Ecosystem string
	Name      string
	Version   string
}

// Options configures a Client. The zero value uses the public API.
type Options struct {
	HTTP ecosystem.HTTPDoer
	// API overrides the API base URL, for tests.
	API string
}

// Client queries OSV. It is safe for concurrent use.
type Client struct {
	fetch *fetch.Client
	api   string

	mu      sync.Mutex
	queries map[Query]cachedIDs
	// vulns holds the records fetched, for the life of the client.
	vulns *fetch.Cache[*Vuln]
	// packages holds every record of a package Affecting asked about.
	packages *fetch.Cache[[]*Vuln]
}

type cachedIDs struct {
	ids []string
	at  time.Time
}

func New(opts Options) *Client {
	c := &Client{fetch: fetch.New(fetch.Options{HTTP: opts.HTTP, MaxBody: maxResponseSize}), api: opts.API,
		queries: map[Query]cachedIDs{}, vulns: fetch.NewCache[*Vuln](0),
		packages: fetch.NewCache[[]*Vuln](queryCacheTTL)}
	if c.api == "" {
		c.api = DefaultAPI
	}
	if !strings.HasSuffix(c.api, "/") {
		c.api += "/"
	}
	return c
}

// Compare orders two versions of the queried ecosystem; ok is false when it
// cannot. It lets the client pick the fixed version that applies.
type Compare func(a, b string) (c int, ok bool)

// Advisories returns the advisories affecting each query, in query order.
// compare may be nil, in which case Advisory.Fixed is left empty. An error
// means OSV could not be asked at all; a record that fails to load is
// skipped.
func (c *Client) Advisories(ctx context.Context, queries []Query, compare Compare) ([][]ecosystem.Advisory, error) {
	ctx, sp := timing.Start(ctx, timing.Phase, "osv.advisories", "")
	defer sp.End()
	sp.Int("queries", int64(len(queries)))
	ids, err := c.queryIDs(ctx, queries)
	if err != nil {
		return nil, err
	}
	var all []string
	seen := map[string]bool{}
	for _, list := range ids {
		for _, id := range list {
			if !seen[id] {
				seen[id] = true
				all = append(all, id)
			}
		}
	}
	vulns := c.fetchVulns(ctx, all)

	out := make([][]ecosystem.Advisory, len(queries))
	for i, q := range queries {
		out[i] = advisoriesFor(q, ids[i], vulns, compare)
	}
	return out, nil
}

// queryIDs returns the vulnerability IDs affecting each query, using the
// cache and batching the rest.
func (c *Client) queryIDs(ctx context.Context, queries []Query) ([][]string, error) {
	out := make([][]string, len(queries))
	var pending []int
	memo := fetch.MemoFrom(ctx)
	c.mu.Lock()
	for i, q := range queries {
		if hit, ok := c.queries[q]; ok && time.Since(hit.at) < queryCacheTTL {
			out[i] = hit.ids
			continue
		}
		if memo != nil {
			// Another client of the command asked already.
			if ids, ok := memo.Kept(c.memoKey(q)); ok {
				out[i] = ids.([]string)
				continue
			}
		}
		pending = append(pending, i)
	}
	c.mu.Unlock()

	// A result with a page token has more IDs; ask again for that query
	// alone with the token until it runs out.
	tokens := map[int]string{}
	for len(pending) > 0 {
		var next []int
		for start := 0; start < len(pending); start += batchLimit {
			chunk := pending[start:min(start+batchLimit, len(pending))]
			results, err := c.queryBatch(ctx, queries, chunk, tokens)
			if err != nil {
				return nil, err
			}
			for j, at := range chunk {
				for _, v := range results[j].Vulns {
					out[at] = append(out[at], v.ID)
				}
				if results[j].NextPageToken != "" {
					tokens[at] = results[j].NextPageToken
					next = append(next, at)
				} else {
					delete(tokens, at)
				}
			}
		}
		pending = next
	}

	now := time.Now()
	c.mu.Lock()
	for i, q := range queries {
		if out[i] == nil {
			out[i] = []string{}
		}
		c.queries[q] = cachedIDs{ids: out[i], at: now}
		if memo != nil {
			memo.Keep(c.memoKey(q), out[i])
		}
	}
	c.mu.Unlock()
	return out, nil
}

// memoKey is q's key in a command's fetch.Memo.
func (c *Client) memoKey(q Query) string {
	return "osv\x00" + c.api + "\x00" + q.Ecosystem + "\x00" + q.Name + "\x00" + q.Version
}

type batchResult struct {
	Vulns []struct {
		ID string `json:"id"`
	} `json:"vulns"`
	NextPageToken string `json:"next_page_token"`
}

func (c *Client) queryBatch(ctx context.Context, queries []Query, chunk []int, tokens map[int]string) ([]batchResult, error) {
	type pkg struct {
		Name      string `json:"name"`
		Ecosystem string `json:"ecosystem"`
	}
	type query struct {
		Package   pkg    `json:"package"`
		Version   string `json:"version"`
		PageToken string `json:"page_token,omitempty"`
	}
	body := struct {
		Queries []query `json:"queries"`
	}{}
	for _, at := range chunk {
		q := queries[at]
		body.Queries = append(body.Queries, query{Package: pkg{q.Name, q.Ecosystem}, Version: q.Version, PageToken: tokens[at]})
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Results []batchResult `json:"results"`
	}
	// A batch query reads and changes nothing, so it is safe to retry.
	answer, err := c.fetch.Do(ctx, fetch.Request{Method: http.MethodPost, URL: c.api + "v1/querybatch", Body: data, Retry: true,
		Header: http.Header{"Accept": {"application/json"}, "Content-Type": {"application/json"}}})
	if err != nil {
		return nil, describe(err)
	}
	if err := json.Unmarshal(answer.Body, &resp); err != nil {
		return nil, fmt.Errorf("%s: unreadable answer", fetch.Host(c.api))
	}
	if len(resp.Results) != len(chunk) {
		return nil, fmt.Errorf("%s: %d results for %d queries", fetch.Host(c.api), len(resp.Results), len(chunk))
	}
	return resp.Results, nil
}

// fetchVulns loads each record once, with a few requests in flight. A
// record that fails to load is left out, and asked for again next time.
func (c *Client) fetchVulns(ctx context.Context, ids []string) map[string]*Vuln {
	out := make(map[string]*Vuln, len(ids))
	var mu sync.Mutex
	work := make(chan string)
	var wg sync.WaitGroup
	for range min(fetchWorkers, len(ids)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range work {
				req := fetch.Request{URL: c.api + "v1/vulns/" + url.PathEscape(id), Header: http.Header{"Accept": {"application/json"}}}
				v, err := fetch.Get(ctx, c.fetch, c.vulns, req, func(resp *fetch.Response) (*Vuln, error) {
					var v Vuln
					if err := json.Unmarshal(resp.Body, &v); err != nil {
						return nil, err
					}
					return &v, nil
				})
				if err == nil {
					mu.Lock()
					out[id] = v
					mu.Unlock()
				}
			}
		}()
	}
feed:
	for _, id := range ids {
		select {
		case work <- id:
		case <-ctx.Done():
			break feed
		}
	}
	close(work)
	wg.Wait()
	return out
}

// describe names OSV in a failure that is not the caller's cancellation. A
// failed request already reads "host: reason", as in every ecosystem.
func describe(err error) error {
	var fe *fetch.Error
	if fetch.IsContext(err) || errors.As(err, &fe) {
		return err
	}
	return fmt.Errorf("osv: %w", err)
}

// Vuln is the part of an OSV record guget reads.
type Vuln struct {
	ID      string   `json:"id"`
	Summary string   `json:"summary"`
	Details string   `json:"details"`
	Aliases []string `json:"aliases"`
	// Withdrawn is when the record was withdrawn, or empty.
	Withdrawn string `json:"withdrawn"`
	Severity  []struct {
		Type  string `json:"type"`
		Score string `json:"score"`
	} `json:"severity"`
	Affected   []Affected `json:"affected"`
	References []struct {
		Type string `json:"type"`
		URL  string `json:"url"`
	} `json:"references"`
	DatabaseSpecific struct {
		Severity string `json:"severity"`
	} `json:"database_specific"`
}

// Affected is what a record says of one package.
type Affected struct {
	Package struct {
		Ecosystem string `json:"ecosystem"`
		Name      string `json:"name"`
	} `json:"package"`
	Ranges []struct {
		Type   string  `json:"type"`
		Events []Event `json:"events"`
	} `json:"ranges"`
	Versions          []string `json:"versions"`
	EcosystemSpecific struct {
		Severity string `json:"severity"`
	} `json:"ecosystem_specific"`
	DatabaseSpecific struct {
		// Informational is RustSec's kind of an advisory that is not a
		// vulnerability: unmaintained, unsound, or notice.
		Informational string `json:"informational"`
	} `json:"database_specific"`
}

// of reports whether a is about q's package.
func (a *Affected) of(q Query) bool {
	return strings.EqualFold(a.Package.Ecosystem, q.Ecosystem) && samePackage(q.Ecosystem, a.Package.Name, q.Name)
}

// Event is one boundary of an affected range.
type Event struct {
	Introduced   string `json:"introduced,omitempty"`
	Fixed        string `json:"fixed,omitempty"`
	LastAffected string `json:"last_affected,omitempty"`
	Limit        string `json:"limit,omitempty"`
}

// advisoriesFor turns the records one query matched into advisories, one per
// alias group: records that share an ID or an alias, directly or through
// another record, are one advisory.
func advisoriesFor(q Query, ids []string, vulns map[string]*Vuln, compare Compare) []ecosystem.Advisory {
	var records []*Vuln
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		v := vulns[id]
		if v == nil {
			// The batch named it but its record failed to load: report what
			// is known rather than let the package look clean.
			v = &Vuln{ID: id}
		}
		if v.Withdrawn != "" {
			continue
		}
		records = append(records, v)
	}

	// Join records by every name they go by, so that A aliasing X and B
	// aliasing Y end up together when C aliases both.
	parent := make([]int, len(records))
	for i := range parent {
		parent[i] = i
	}
	find := func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	owner := map[string]int{}
	for i, v := range records {
		for _, name := range names(v) {
			if j, ok := owner[name]; ok {
				parent[find(i)] = find(j)
			} else {
				owner[name] = i
			}
		}
	}
	groupOf := map[int]int{}
	var groups [][]*Vuln
	for i, v := range records {
		root := find(i)
		g, ok := groupOf[root]
		if !ok {
			g = len(groups)
			groupOf[root] = g
			groups = append(groups, nil)
		}
		groups[g] = append(groups[g], v)
	}

	advisories := []ecosystem.Advisory{}
	for _, g := range groups {
		sort.SliceStable(g, func(i, j int) bool { return rank(g[i].ID) < rank(g[j].ID) })
		lead := g[0]
		adv := ecosystem.Advisory{
			ID:      lead.ID,
			Aliases: []string{},
			Title:   title(lead),
			URL:     advisoryURL(lead),
		}
		known := map[string]bool{lead.ID: true}
		for _, v := range g {
			for _, name := range names(v) {
				if !known[name] {
					known[name] = true
					adv.Aliases = append(adv.Aliases, name)
				}
			}
			if adv.Severity == "" {
				adv.Severity = severity(v)
			}
			if adv.Range == "" {
				adv.Range, adv.Fixed = affected(v, q, compare)
			}
			// RustSec's classification decides, as in cargo audit, which
			// reports an informational advisory as a warning, not a
			// vulnerability (rustsec/src/report.rs, find_warnings), even
			// when GitHub publishes a copy with a severity.
			if adv.Informational == "" {
				adv.Informational = informational(v, q)
			}
		}
		sort.Strings(adv.Aliases)
		if adv.Severity == "" {
			adv.Severity = "unknown"
		}
		advisories = append(advisories, adv)
	}
	return advisories
}

// names are every identifier a record goes by: its ID and its aliases.
func names(v *Vuln) []string {
	return append([]string{v.ID}, v.Aliases...)
}

// informational is the kind of RustSec informational advisory v is for q's
// package (unmaintained, unsound, notice), or empty for a vulnerability.
func informational(v *Vuln, q Query) string {
	for _, a := range v.Affected {
		if !a.of(q) {
			continue
		}
		if kind := strings.ToLower(strings.TrimSpace(a.DatabaseSpecific.Informational)); kind != "" {
			return kind
		}
	}
	return ""
}

// rank orders IDs so the record with the most useful metadata leads: GitHub
// advisories have a severity and a stable page.
func rank(id string) int {
	switch {
	case strings.HasPrefix(id, "GHSA-"):
		return 0
	case strings.HasPrefix(id, "GO-"), strings.HasPrefix(id, "RUSTSEC-"), strings.HasPrefix(id, "PYSEC-"):
		return 1
	case strings.HasPrefix(id, "CVE-"):
		return 3
	}
	return 2
}

func title(v *Vuln) string {
	if v.Summary != "" {
		return v.Summary
	}
	details := strings.TrimSpace(v.Details)
	if line, _, ok := strings.Cut(details, "\n"); ok {
		details = line
	}
	if len(details) > 120 {
		details = strings.TrimSpace(details[:117]) + "..."
	}
	if details == "" {
		return v.ID
	}
	return details
}

func advisoryURL(v *Vuln) string {
	if strings.HasPrefix(v.ID, "GHSA-") {
		return "https://github.com/advisories/" + v.ID
	}
	return "https://osv.dev/vulnerability/" + v.ID
}

// severity is the record's rating in GitHub's words (low, moderate, high,
// critical), from its database field or a CVSS v3 vector.
func severity(v *Vuln) string {
	if s := normalizeSeverity(v.DatabaseSpecific.Severity); s != "" {
		return s
	}
	for _, a := range v.Affected {
		if s := normalizeSeverity(a.EcosystemSpecific.Severity); s != "" {
			return s
		}
	}
	for _, s := range v.Severity {
		if s.Type == "CVSS_V3" {
			if score, ok := cvss3Score(s.Score); ok {
				return cvssRating(score)
			}
		}
	}
	return ""
}

func normalizeSeverity(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical":
		return "critical"
	case "high":
		return "high"
	case "moderate", "medium":
		return "moderate"
	case "low":
		return "low"
	}
	return ""
}

// affected describes the ranges of v that apply to q's package, and the
// fixed version of the range q.Version falls in.
func affected(v *Vuln, q Query, compare Compare) (rangeText, fixed string) {
	var parts []string
	for _, a := range v.Affected {
		if !a.of(q) {
			continue
		}
		for _, r := range a.Ranges {
			if r.Type == "GIT" {
				continue
			}
			for _, seg := range segments(r.Events) {
				parts = append(parts, seg.String())
				if fixed == "" && seg.fixed != "" && compare != nil && seg.contains(q.Version, compare) {
					fixed = seg.fixed
				}
			}
		}
	}
	return strings.Join(parts, " || "), fixed
}

func samePackage(eco, a, b string) bool {
	if eco == EcosystemPyPI {
		return pep503(a) == pep503(b)
	}
	return a == b
}

// pep503 normalizes a Python project name: case-insensitive, with runs of
// -, _, and . equivalent.
func pep503(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		if r == '-' || r == '_' || r == '.' {
			dash = true
			continue
		}
		if dash && b.Len() > 0 {
			b.WriteByte('-')
		}
		dash = false
		b.WriteRune(r)
	}
	return b.String()
}

type segment struct{ introduced, fixed, lastAffected string }

func (s segment) String() string {
	var parts []string
	if !unbounded(s.introduced) {
		parts = append(parts, ">="+s.introduced)
	}
	switch {
	case s.fixed != "":
		parts = append(parts, "<"+s.fixed)
	case s.lastAffected != "":
		parts = append(parts, "<="+s.lastAffected)
	}
	if len(parts) == 0 {
		return "*"
	}
	return strings.Join(parts, " ")
}

func (s segment) contains(version string, compare Compare) bool {
	if !unbounded(s.introduced) {
		if c, ok := compare(version, s.introduced); !ok || c < 0 {
			return false
		}
	}
	if s.fixed != "" {
		if c, ok := compare(version, s.fixed); !ok || c >= 0 {
			return false
		}
	}
	if s.lastAffected != "" {
		if c, ok := compare(version, s.lastAffected); !ok || c > 0 {
			return false
		}
	}
	return true
}

// unbounded reports whether an introduced event starts at the first
// version: OSV's "0", or "0.0.0-0", the lowest SemVer, as RustSec writes it.
func unbounded(introduced string) bool {
	return introduced == "" || introduced == "0" || introduced == "0.0.0-0"
}

// segments pairs a range's events into introduced..fixed spans.
func segments(events []Event) []segment {
	var out []segment
	var cur *segment
	for _, e := range events {
		switch {
		case e.Introduced != "":
			if cur != nil {
				out = append(out, *cur)
			}
			cur = &segment{introduced: e.Introduced}
		case e.Fixed != "" && cur != nil:
			cur.fixed = e.Fixed
			out = append(out, *cur)
			cur = nil
		case e.LastAffected != "" && cur != nil:
			cur.lastAffected = e.LastAffected
			out = append(out, *cur)
			cur = nil
		}
	}
	if cur != nil {
		out = append(out, *cur)
	}
	return out
}
