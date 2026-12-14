package feed

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/nulifyer/guget/internal/logging"
)

// adoConfirmations is how many packages an Azure DevOps search asks the
// feed about at once.
const adoConfirmations = 8

// packageIDPattern matches a query that could be a package's whole ID.
var packageIDPattern = regexp.MustCompile(`^\w+([.-]\w+)*$`)

// adoFound is what one place an Azure DevOps search asks answered.
type adoFound struct {
	place   string
	results []SearchResult
	err     error
}

// adoConfirmed is the feed's answer about one package.
type adoConfirmed struct {
	key string
	pkg *PackageInfo
	err error
}

// searchADO searches an Azure DevOps feed. The feed's own search asks its
// upstream sources and can take half a minute, so two fast searches stand
// in for it: the feed's REST API, which knows the packages the feed already
// holds, and each public upstream, such as nuget.org, asked directly.
// Neither says which versions the feed offers: an upstream may have newer
// ones than the feed serves, or packages it does not serve at all. So what
// they find is Unconfirmed until the feed's registration, which restore's
// versions agree with, answers for that package. It supplies the version,
// and a package it does not have is dropped. The upstream's download count,
// and its description when the feed has none, stay.
func (s *NugetService) searchADO(ctx context.Context, query string, opts SearchOptions, report func([]SearchResult)) ([]SearchResult, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	upstreams := s.adoUpstreams
	if opts.PrivateQuery {
		upstreams = nil
	}
	logging.Debug("[%s] ADO REST API search query=%q take=%d upstreams=%d", s.sourceName, query, opts.Take, len(upstreams))

	found := make(chan adoFound)
	searching := 0
	search := func(place string, run func() ([]SearchResult, error)) {
		searching++
		go func() {
			results, err := run()
			select {
			case found <- adoFound{place, results, err}:
			case <-ctx.Done():
			}
		}()
	}
	// The exact ID is what is left to look up when an upstream cannot be
	// searched: the feed itself finds it there.
	lookedUp := false
	lookUpExact := func() {
		if lookedUp || !packageIDPattern.MatchString(query) {
			return
		}
		lookedUp = true
		search("exact ID", func() ([]SearchResult, error) {
			pkg, err := s.SearchExactContext(ctx, query)
			if errors.Is(err, ErrPackageNotFound) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			return []SearchResult{{ID: pkg.ID, Description: pkg.Description}}, nil
		})
	}
	search("feed", func() ([]SearchResult, error) { return s.searchADOLocalContext(ctx, query, opts.Take) })
	for _, upstream := range upstreams {
		search(upstream.service.sourceName, func() ([]SearchResult, error) {
			return upstream.search(ctx, query, opts)
		})
	}
	if len(upstreams) < len(s.adoUpstreams) {
		lookUpExact()
	}

	// rows are the results in the order found; dropped ones are nil.
	var rows []*SearchResult
	byKey := map[string]int{}
	results := func() []SearchResult {
		var out []SearchResult
		for _, row := range rows {
			if row != nil {
				out = append(out, *row)
			}
		}
		return out
	}
	var queue []string
	var lastErr error
	confirmed := make(chan adoConfirmed)
	confirming, unanswered := 0, 0

	add := func(a adoFound) {
		searching--
		if a.err != nil {
			logging.Warn("[%s] search source %s failed: %v", s.sourceName, a.place, a.err)
			lastErr = a.err
			if a.place != "feed" {
				lookUpExact()
			}
			return
		}
		for _, r := range a.results {
			key := strings.ToLower(r.ID)
			if at, ok := byKey[key]; ok {
				if rows[at] != nil {
					fillSearchResult(rows[at], r)
				}
				continue
			}
			r.Version, r.Versions, r.Unconfirmed = "", nil, true
			byKey[key] = len(rows)
			rows = append(rows, &r)
			queue = append(queue, key)
		}
	}
	confirm := func(c adoConfirmed) {
		confirming--
		at := byKey[c.key]
		if errors.Is(c.err, ErrPackageNotFound) {
			rows[at] = nil
			return
		}
		row := rows[at]
		row.Unconfirmed = false
		if c.err != nil {
			// The package was found; only its version is unknown.
			if unanswered++; unanswered == 1 {
				logging.Warn("[%s] no version of %s from the feed: %v", s.sourceName, row.ID, c.err)
			}
			return
		}
		version, ok := searchVersionOf(c.pkg, opts.Prerelease)
		if !ok {
			rows[at] = nil
			return
		}
		row.Version = version
		fillSearchResult(row, SearchResult{Description: c.pkg.Description})
	}

	for searching > 0 || confirming > 0 || len(queue) > 0 {
		for confirming < adoConfirmations && len(queue) > 0 {
			key := queue[0]
			queue = queue[1:]
			id := rows[byKey[key]].ID
			confirming++
			go func() {
				pkg, err := s.SearchExactContext(ctx, id)
				select {
				case confirmed <- adoConfirmed{key, pkg, err}:
				case <-ctx.Done():
				}
			}()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case a := <-found:
			add(a)
		case c := <-confirmed:
			confirm(c)
		}
		if report != nil && len(rows) > 0 {
			report(results())
		}
	}
	// A canceled lookup fails like any other; its search was canceled.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := results()
	if len(out) == 0 && lastErr != nil {
		return nil, lastErr
	}
	logging.Debug("[%s] ADO search returned %d results of %d found", s.sourceName, len(out), len(rows))
	return out, nil
}

// fillSearchResult fills what r lacks from other, except its version, which
// only the source itself can give.
func fillSearchResult(r *SearchResult, other SearchResult) {
	if r.Description == "" {
		r.Description = other.Description
	}
	if len(r.Authors) == 0 {
		r.Authors = other.Authors
	}
	if len(r.Tags) == 0 {
		r.Tags = other.Tags
	}
	if r.TotalDownloads == nil {
		r.TotalDownloads = other.TotalDownloads
	}
	if r.Verified == nil {
		r.Verified = other.Verified
	}
}

// searchVersionOf is the version a search shows for pkg: the newest listed
// stable one, or the newest listed one when prereleases are searched or pkg
// has no stable version. It reports false when pkg has no listed version,
// which a search leaves out.
func searchVersionOf(pkg *PackageInfo, prerelease bool) (string, bool) {
	newest := ""
	for _, v := range pkg.Versions { // newest first
		if v.Unlisted {
			continue
		}
		if prerelease || !v.SemVer.IsPreRelease() {
			return v.SemVer.String(), true
		}
		if newest == "" {
			newest = v.SemVer.String()
		}
	}
	return newest, newest != ""
}
