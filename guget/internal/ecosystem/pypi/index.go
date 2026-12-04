package pypi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"path"
	"sort"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
	"net/url"
	"time"
)

const (
	// simpleJSON is PEP 691's media type for the JSON simple API.
	simpleJSON = "application/vnd.pypi.simple.v1+json"
	// maxConcurrentFetches bounds simultaneous index requests.
	maxConcurrentFetches = 8
	// pageTTL is how long a fetched project page answers later Assess calls.
	pageTTL     = 15 * time.Minute
	maxPageSize = 256 << 20
)

type pageKey struct{ index, name string }

// projectPage is what the index says about one project.
type projectPage struct {
	versions []Version
	// yanked maps a normalized version whose every file is yanked to the
	// reason given, possibly empty.
	yanked map[string]string
	// status is the PEP 792 project status when it is not "active".
	status, statusReason string
}

// simpleDoc is a PEP 691 project page with PEP 700 versions and PEP 792
// project status.
type simpleDoc struct {
	Name     string   `json:"name"`
	Versions []string `json:"versions"`
	Files    []struct {
		Filename string          `json:"filename"`
		Yanked   json.RawMessage `json:"yanked"`
	} `json:"files"`
	ProjectStatus *struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
	} `json:"project-status"`
}

// notFound is an index's answer that it has no such project.
type notFound struct{ name, host string }

func (e *notFound) Error() string { return e.name + " is not on " + e.host }

// isNotFound reports whether err is an index's "no such project", which
// the page cache keeps like a page.
func isNotFound(err error) bool {
	var nf *notFound
	return errors.As(err, &nf)
}

// pageRequest is the request for one project's page.
func (a *Adapter) pageRequest(key pageKey) fetch.Request {
	return fetch.Request{URL: key.index + key.name + "/", Auth: a.authorization(key.index),
		Header: http.Header{"Accept": {simpleJSON}}, MaxBody: maxPageSize}
}

// page fetches one project's page once (refreshed after pageTTL), however
// many callers ask concurrently. Failures other than "not found" are not
// kept.
func (a *Adapter) page(ctx context.Context, key pageKey) (*projectPage, error) {
	req := a.pageRequest(key)
	return a.pages.Get(ctx, fetch.Key(req), func(ctx context.Context, _ **projectPage) (*projectPage, error) {
		return a.fetchPage(ctx, key, req)
	})
}

func (a *Adapter) fetchPage(ctx context.Context, key pageKey, req fetch.Request) (*projectPage, error) {
	host := displayIndex(key.index)
	resp, err := a.fetch.Do(ctx, req)
	if err != nil {
		var fe *fetch.Error
		switch code := fetch.StatusCode(err); {
		case fetch.IsContext(err):
			return nil, err
		case code == http.StatusNotFound:
			return nil, &notFound{key.name, host}
		case code == http.StatusNotAcceptable:
			return nil, fmt.Errorf("index %s does not offer the JSON simple API", key.index)
		case code == http.StatusUnauthorized || code == http.StatusForbidden:
			errors.As(err, &fe)
			return nil, fmt.Errorf("%s: %s (credentials missing or refused)", host, fe.Reason)
		case errors.As(err, &fe):
			return nil, fmt.Errorf("%s: %s", host, fe.Reason)
		}
		return nil, fmt.Errorf("%s: %v", host, err)
	}
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if media != simpleJSON && media != "application/json" {
		return nil, fmt.Errorf("index %s does not offer the JSON simple API", key.index)
	}
	var doc simpleDoc
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		return nil, fmt.Errorf("%s: unreadable answer for %s", host, key.name)
	}
	return buildPage(key.name, &doc), nil
}

func buildPage(name string, doc *simpleDoc) *projectPage {
	page := &projectPage{yanked: map[string]string{}}
	type fileCount struct {
		files, yanked int
		reason        string
	}
	counts := map[string]*fileCount{}
	byVersion := map[string]Version{}
	for _, f := range doc.Files {
		raw := fileVersion(name, f.Filename)
		v, err := ParseVersion(raw)
		if raw == "" || err != nil {
			continue
		}
		key := v.String()
		if _, ok := byVersion[key]; !ok {
			byVersion[key] = v
		}
		c := counts[key]
		if c == nil {
			c = &fileCount{}
			counts[key] = c
		}
		c.files++
		if yanked, reason := parseYanked(f.Yanked); yanked {
			c.yanked++
			if c.reason == "" {
				c.reason = reason
			}
		}
	}
	for key, c := range counts {
		if c.files > 0 && c.yanked == c.files {
			page.yanked[key] = c.reason
		}
	}
	if len(doc.Versions) > 0 {
		for _, raw := range doc.Versions {
			if v, err := ParseVersion(raw); err == nil {
				page.versions = append(page.versions, v)
			}
		}
	} else {
		for _, v := range byVersion {
			page.versions = append(page.versions, v)
		}
	}
	sort.Slice(page.versions, func(i, j int) bool { return CompareVersions(page.versions[i], page.versions[j]) < 0 })
	if s := doc.ProjectStatus; s != nil && s.Status != "" && s.Status != "active" {
		page.status, page.statusReason = s.Status, s.Reason
	}
	return page
}

// parseYanked reads PEP 691's yanked field: false, true, or a reason.
func parseYanked(raw json.RawMessage) (bool, string) {
	if len(raw) == 0 {
		return false, ""
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b, ""
	}
	var reason string
	if json.Unmarshal(raw, &reason) == nil {
		return true, reason
	}
	return false, ""
}

// fileVersion is the version in a distribution file name: the second field
// of a wheel or egg, what follows the project name in an sdist.
func fileVersion(project, filename string) string {
	for _, ext := range []string{".whl", ".egg"} {
		if strings.HasSuffix(filename, ext) {
			parts := strings.Split(strings.TrimSuffix(filename, ext), "-")
			if len(parts) < 2 {
				return ""
			}
			return parts[1]
		}
	}
	for _, ext := range sdistExtensions {
		if !strings.HasSuffix(filename, ext) {
			continue
		}
		stem := strings.TrimSuffix(filename, ext)
		want := normalize(project)
		for i := 0; i < len(stem); i++ {
			if stem[i] == '-' && normalize(stem[:i]) == want {
				return stem[i+1:]
			}
		}
		if dash := strings.LastIndexByte(stem, '-'); dash > 0 {
			return stem[dash+1:]
		}
		return ""
	}
	return ""
}

// displayIndex names an index in messages: its host, or the URL when the
// host is not PyPI's alone.
func displayIndex(index string) string {
	u, err := url.Parse(index)
	if err != nil || u.Host == "" {
		return index
	}
	if p := strings.Trim(path.Clean(u.Path), "/"); p != "" && p != "simple" {
		return u.Host + "/" + p
	}
	return u.Host
}

// candidates lists the indexes dep may come from, in search order: the
// project's indexes when Load had to guess, else dep.Source alone.
func (a *Adapter) candidates(project ecosystem.Project, dep ecosystem.Dependency) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if c := a.guesses[guessKey{project.Manifest, normalize(dep.Name), dep.Source}]; len(c) > 0 {
		return c
	}
	return []string{dep.Source}
}

// lookupResult is one package looked up across its candidate indexes.
type lookupResult struct {
	page *projectPage
	from string // the index that answered
	err  error
}

// lookup asks each index in turn, moving on when one does not have the
// project, as uv's first-index strategy and Poetry's priorities do.
func (a *Adapter) lookup(ctx context.Context, name string, indexes []string) lookupResult {
	var hosts []string
	for _, index := range indexes {
		page, err := a.page(ctx, pageKey{index, name})
		var nf *notFound
		if errors.As(err, &nf) {
			hosts = append(hosts, nf.host)
			continue
		}
		return lookupResult{page, index, err}
	}
	return lookupResult{err: fmt.Errorf("%s is not on %s", name, strings.Join(hosts, " or "))}
}

func (a *Adapter) Assess(ctx context.Context, projects []ecosystem.Project) [][]ecosystem.Assessment {
	out := make([][]ecosystem.Assessment, len(projects))
	cands := make([][][]string, len(projects))
	jobs := map[string]*lookupResult{}
	jobKey := func(name string, indexes []string) string {
		return name + "\x00" + strings.Join(indexes, "\x00")
	}
	for i, project := range projects {
		out[i] = make([]ecosystem.Assessment, len(project.Dependencies))
		cands[i] = make([][]string, len(project.Dependencies))
		for j, dep := range project.Dependencies {
			out[i][j].Advisories = []ecosystem.Advisory{}
			if dep.Source != "" {
				cands[i][j] = a.candidates(project, dep)
				jobs[jobKey(normalize(dep.Name), cands[i][j])] = &lookupResult{}
			}
		}
	}

	var advisories sync.WaitGroup
	advisories.Add(1)
	go func() {
		defer advisories.Done()
		a.assessAdvisories(ctx, projects, cands, out)
	}()

	sem := make(chan struct{}, maxConcurrentFetches)
	var wg sync.WaitGroup
	for key, r := range jobs {
		name, rest, _ := strings.Cut(key, "\x00")
		indexes := strings.Split(rest, "\x00")
		wg.Add(1)
		go func(r *lookupResult) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				r.err = ctx.Err()
				return
			}
			defer func() { <-sem }()
			*r = a.lookup(ctx, name, indexes)
		}(r)
	}
	wg.Wait()
	advisories.Wait()

	for i, project := range projects {
		for j, dep := range project.Dependencies {
			if dep.Source == "" {
				continue
			}
			r := jobs[jobKey(normalize(dep.Name), cands[i][j])]
			if r.err != nil {
				out[i][j].Err = errorText(r.err)
				continue
			}
			if r.from != dep.Source {
				out[i][j].Source = r.from
			}
			assessFromPage(&out[i][j], dep, r.page)
		}
	}
	return out
}

func errorText(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	}
	return err.Error()
}

func assessFromPage(result *ecosystem.Assessment, dep ecosystem.Dependency, page *projectPage) {
	var available []Version
	for _, v := range page.versions {
		if _, yanked := page.yanked[v.String()]; !yanked {
			available = append(available, v)
		}
	}
	// Latest is the highest final release, or the highest pre-release when
	// the project has published nothing else.
	var latest, latestPre *Version
	for i := range available {
		v := &available[i]
		if v.IsPrerelease() {
			latestPre = v
		} else {
			latest = v
		}
	}
	if latest == nil {
		latest = latestPre
	}
	if latest != nil {
		result.Latest = latest.raw
	}
	if dep.EffectiveSpec == "" {
		result.Wanted = result.Latest
	} else if c, err := parseConstraint(dep.EffectiveSpec); err == nil {
		if v, ok := best(available, c); ok {
			result.Wanted = v.raw
		} else if c.exactPin() {
			// PEP 592: an exact pin may still select a yanked release.
			if v, ok := best(page.versions, c); ok {
				result.Wanted = v.raw
			}
		}
	}
	if dep.Resolved != "" {
		if v, err := ParseVersion(dep.Resolved); err == nil {
			if reason, yanked := page.yanked[v.String()]; yanked {
				result.Deprecated = "yanked"
				if reason != "" {
					result.Deprecated = "yanked: " + reason
				}
			}
		}
	}
	if result.Deprecated == "" && page.status != "" {
		result.Deprecated = "project is " + page.status
		if page.statusReason != "" {
			result.Deprecated += ": " + page.statusReason
		}
	}
	if len(page.versions) == 0 && page.status == "" {
		result.Err = "the index lists no versions"
	}
}

// publicIndex reports whether index is PyPI itself. Only PyPI's packages are
// sent to OSV: names from a private index or a mirror stay private.
func publicIndex(index string) bool {
	u, err := url.Parse(index)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return false
	}
	switch strings.ToLower(u.Host) {
	case "pypi.org", "www.pypi.org", "pypi.python.org":
	default:
		return false
	}
	return strings.TrimSuffix(u.Path, "/") == "/simple"
}

// unchecked says why a dependency is not sent to OSV, or "" when it may be.
// Only packages known to come from PyPI are: when a project can also
// resolve from another index and the lockfile does not say PyPI served the
// package, its name may be private.
func unchecked(dep ecosystem.Dependency, indexes []string) string {
	if dep.Source == "" {
		return "not checked: not installed from an index"
	}
	for _, idx := range indexes {
		if publicIndex(idx) {
			continue
		}
		if len(indexes) == 1 {
			return "not checked: " + displayIndex(idx) + " is not PyPI"
		}
		return "not checked: this project also installs from " + displayIndex(idx)
	}
	if dep.Resolved == "" {
		return "not checked: no lockfile pins a version"
	}
	if _, err := ParseVersion(dep.Resolved); err != nil {
		return fmt.Sprintf("not checked: %q is not a PEP 440 version", dep.Resolved)
	}
	return ""
}

// assessAdvisories asks OSV about the resolved version of every dependency
// known to come from PyPI.
func (a *Adapter) assessAdvisories(ctx context.Context, projects []ecosystem.Project, cands [][][]string, out [][]ecosystem.Assessment) {
	type at struct{ i, j int }
	index := map[osv.Query]int{}
	var queries []osv.Query
	var rows [][]at
	for i, project := range projects {
		for j, dep := range project.Dependencies {
			if reason := unchecked(dep, cands[i][j]); reason != "" {
				out[i][j].AdvisoryErr = reason
				continue
			}
			v, _ := ParseVersion(dep.Resolved)
			q := osv.Query{Ecosystem: osv.EcosystemPyPI, Name: normalize(dep.Name), Version: v.String()}
			k, ok := index[q]
			if !ok {
				k = len(queries)
				index[q] = k
				queries = append(queries, q)
				rows = append(rows, nil)
			}
			rows[k] = append(rows[k], at{i, j})
		}
	}
	if len(queries) == 0 {
		return
	}
	found, err := a.osv.Advisories(ctx, queries, Versioning{}.Compare)
	for k, list := range rows {
		for _, row := range list {
			if err != nil {
				out[row.i][row.j].AdvisoryErr = errorText(err)
				continue
			}
			out[row.i][row.j].Advisories = found[k]
		}
	}
}
