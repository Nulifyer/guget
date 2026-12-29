package pypi

import (
	"cmp"
	"context"
	"encoding/base64"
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
	// simpleAccept asks for the JSON simple API and accepts PEP 503 HTML,
	// as pip and uv do.
	simpleAccept = simpleJSON + ", application/vnd.pypi.simple.v1+html;q=0.2, text/html;q=0.01"
	// maxConcurrentFetches bounds simultaneous index requests of one
	// Assess call.
	maxConcurrentFetches = 8
	// maxInFlight bounds the adapter's requests in flight at once, across
	// concurrent Assess calls, metadata, and dependency trees, so that a
	// large workspace does not run into an index's rate limit.
	maxInFlight = 16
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
	// files are the project's distribution files.
	files []distFile
}

// distFile is one distribution file a project page lists.
type distFile struct {
	filename string
	// url is absolute, without its #hash fragment.
	url string
	// version is the normalized version the file name carries.
	version string
	yanked  bool
	// coreMetadata is set when the index serves the file's metadata at
	// url + ".metadata" (PEP 658/714).
	coreMetadata bool
	// uploaded is the PEP 700 upload time, or zero.
	uploaded time.Time
	// requiresPython is the file's Requires-Python (PEP 503's
	// data-requires-python), or empty.
	requiresPython string
	// hashes are the file's digests by algorithm (PEP 691, or PEP 503's
	// URL fragment).
	hashes map[string]string
	// size is the file's size in bytes (PEP 700), or -1.
	size int64
}

// simpleDoc is a PEP 691 project page with PEP 700 versions and PEP 792
// project status.
type simpleDoc struct {
	Name          string       `json:"name"`
	Versions      []string     `json:"versions"`
	Files         []simpleFile `json:"files"`
	ProjectStatus *struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
	} `json:"project-status"`
}

// simpleFile is one file of a PEP 691 page. core-metadata is PEP 714's
// name for PEP 658's dist-info-metadata, which older indexes still send.
type simpleFile struct {
	Filename         string            `json:"filename"`
	URL              string            `json:"url"`
	Yanked           json.RawMessage   `json:"yanked"`
	CoreMetadata     json.RawMessage   `json:"core-metadata"`
	DistInfoMetadata json.RawMessage   `json:"dist-info-metadata"`
	UploadTime       string            `json:"upload-time"`
	RequiresPython   string            `json:"requires-python"`
	Hashes           map[string]string `json:"hashes"`
	Size             *int64            `json:"size"`
}

// hasMetadata reads a core-metadata field: true, or a hash dictionary.
func hasMetadata(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "false" && s != "null"
}

// notFound is an index's answer that it has no such project.
type notFound struct{ name, host string }

func (e *notFound) Error() string        { return e.name + " is not on " + e.host }
func (e *notFound) Is(target error) bool { return target == ecosystem.ErrPackageNotFound }

// isNotFound reports whether err is an index's "no such project", which
// the page cache keeps like a page.
func isNotFound(err error) bool {
	var nf *notFound
	return errors.As(err, &nf)
}

// pageRequest is the request for one project's page.
func (a *Adapter) pageRequest(ctx context.Context, key pageKey) fetch.Request {
	return fetch.Request{URL: key.index + key.name + "/", Auth: a.authorization(ctx, key.index),
		Header: http.Header{"Accept": {simpleAccept}}, MaxBody: maxPageSize}
}

// page fetches one project's page once (refreshed after pageTTL), however
// many callers ask concurrently. Failures other than "not found" are not
// kept.
func (a *Adapter) page(ctx context.Context, key pageKey) (*projectPage, error) {
	if flat := a.flatPage(key.index); flat != "" {
		return a.flatProject(ctx, key, flat)
	}
	req := a.pageRequest(ctx, key)
	return a.pages.Get(ctx, fetch.Key(req), func(ctx context.Context, _ **projectPage) (*projectPage, error) {
		return a.fetchPage(ctx, key, req)
	})
}

// retryAfter401 reports whether a request the index refused should be
// sent again: pip, with its default keyring provider, asks the keyring
// only after an index answers 401. req is updated with the new header.
func (a *Adapter) retryAfter401(ctx context.Context, index string, err error, req *fetch.Request) bool {
	if fetch.StatusCode(err) != http.StatusUnauthorized {
		return false
	}
	a.mu.Lock()
	kr := a.indexAuth[index].keyring
	first := kr != nil && kr.on401 && !a.refused[index]
	if first {
		a.refused[index] = true
	}
	a.mu.Unlock()
	if !first {
		return false
	}
	h, ok := a.credentials(ctx, index)
	if !ok || h == req.Auth {
		return false
	}
	req.Auth = h
	return true
}

// flatProject is name's part of a flat index: the files on its one page
// whose names are name's distributions. The page is fetched once for
// every project, and names nothing, so asking it reveals no package name.
func (a *Adapter) flatProject(ctx context.Context, key pageKey, pageURL string) (*projectPage, error) {
	req := fetch.Request{URL: pageURL, Auth: a.authorization(ctx, key.index),
		Header: http.Header{"Accept": {"text/html"}}, MaxBody: maxPageSize}
	doc, err := a.flatPages.Get(ctx, fetch.Key(req), func(ctx context.Context, _ **simpleDoc) (*simpleDoc, error) {
		resp, err := a.fetch.Do(ctx, req)
		if err != nil {
			return nil, a.pageError(err, key, req)
		}
		d := parseSimpleHTML(resp.Body)
		return &d, nil
	})
	if err != nil {
		return nil, err
	}
	var mine simpleDoc
	for _, f := range doc.Files {
		if distName(f.Filename) == key.name {
			mine.Files = append(mine.Files, f)
		}
	}
	if len(mine.Files) == 0 {
		return nil, &notFound{key.name, displayIndex(key.index)}
	}
	return buildPage(key.name, pageURL, &mine), nil
}

// distName is the normalized project name a distribution file name
// carries: a wheel's first field, or an sdist's name before its version.
func distName(filename string) string {
	if strings.HasSuffix(filename, ".whl") || strings.HasSuffix(filename, ".egg") {
		name, _, _ := strings.Cut(filename, "-")
		return normalize(name)
	}
	for _, ext := range sdistExtensions {
		if stem, ok := strings.CutSuffix(filename, ext); ok {
			// The version starts at the last "-" followed by a digit.
			for i := len(stem) - 1; i > 0; i-- {
				if stem[i] == '-' && i+1 < len(stem) && stem[i+1] >= '0' && stem[i+1] <= '9' {
					return normalize(stem[:i])
				}
			}
		}
	}
	return ""
}

// pageError describes a failed page request. A refusal says whether req
// carried credentials, and a rate limit says it is one, whatever status
// the index chose for it.
func (a *Adapter) pageError(err error, key pageKey, req fetch.Request) error {
	host := displayIndex(key.index)
	var fe *fetch.Error
	if fetch.IsContext(err) {
		return err
	}
	if !errors.As(err, &fe) {
		return fmt.Errorf("%s: %v", host, err)
	}
	sent, password := sentCredentials(req)
	switch code := fe.StatusCode; {
	case fe.RateLimited:
		// Before the ignored codes: a throttled index has not said the
		// project is missing, and "missing" would be cached.
		return fmt.Errorf("%s: %s; the index is limiting requests, try again in a few minutes", host, fe.Detail())
	case code != 0 && a.ignoresCode(key.index, code, sent):
		return &notFound{key.name, host}
	case code == http.StatusNotFound:
		return &notFound{key.name, host}
	case code == http.StatusNotAcceptable:
		return fmt.Errorf("index %s offers neither the JSON nor the HTML simple API", key.index)
	// A refusal reads as in every ecosystem: "credentials missing" when
	// none were sent, "credentials refused" when they were.
	case (code == http.StatusUnauthorized || code == http.StatusForbidden) && !sent:
		return fmt.Errorf("%s: %s (credentials missing)", host, fe.Reason)
	case code == http.StatusUnauthorized && !password:
		return fmt.Errorf("%s: %s (credentials missing; no password for the username)", host, fe.Reason)
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return fmt.Errorf("%s: %s (credentials refused)", host, fe.Reason)
	}
	return fmt.Errorf("%s: %s", host, fe.Detail())
}

// sentCredentials reports whether req carries credentials, and whether
// they include a password or token rather than a bare username.
func sentCredentials(req fetch.Request) (sent, password bool) {
	if u, err := url.Parse(req.URL); err == nil && u.User != nil {
		p, _ := u.User.Password()
		return true, p != ""
	}
	if req.Auth == "" {
		return false, false
	}
	if enc, ok := strings.CutPrefix(req.Auth, "Basic "); ok {
		if raw, err := base64.StdEncoding.DecodeString(enc); err == nil {
			_, p, _ := strings.Cut(string(raw), ":")
			return true, p != ""
		}
	}
	return true, true
}

func (a *Adapter) fetchPage(ctx context.Context, key pageKey, req fetch.Request) (*projectPage, error) {
	host := displayIndex(key.index)
	resp, err := a.fetch.Do(ctx, req)
	if err != nil && a.retryAfter401(ctx, key.index, err, &req) {
		resp, err = a.fetch.Do(ctx, req)
	}
	if err != nil {
		return nil, a.pageError(err, key, req)
	}
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	var doc simpleDoc
	switch media {
	case simpleJSON, "application/json":
		if err := json.Unmarshal(resp.Body, &doc); err != nil {
			return nil, fmt.Errorf("%s: unreadable answer for %s", host, key.name)
		}
	case "text/html", "application/vnd.pypi.simple.v1+html", "application/xhtml+xml":
		doc = parseSimpleHTML(resp.Body)
	default:
		return nil, fmt.Errorf("index %s answered %s with %q, not a simple API page", key.index, key.name, media)
	}
	return buildPage(key.name, req.URL, &doc), nil
}

// buildPage reads a project page; base is its URL, which relative file
// URLs resolve against.
func buildPage(name, base string, doc *simpleDoc) *projectPage {
	page := &projectPage{yanked: map[string]string{}}
	baseURL, _ := url.Parse(base)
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
		df := distFile{filename: f.Filename, version: key, coreMetadata: hasMetadata(f.CoreMetadata) || hasMetadata(f.DistInfoMetadata),
			requiresPython: strings.TrimSpace(f.RequiresPython), hashes: f.Hashes, size: -1}
		if f.Size != nil {
			df.size = *f.Size
		}
		if ref, err := url.Parse(f.URL); err == nil && baseURL != nil && f.URL != "" {
			u := baseURL.ResolveReference(ref)
			u.Fragment, u.RawFragment = "", ""
			df.url = u.String()
		}
		if t, err := time.Parse(time.RFC3339, f.UploadTime); err == nil {
			df.uploaded = t
		}
		df.yanked, _ = parseYanked(f.Yanked)
		page.files = append(page.files, df)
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
//
// With merge, as pip, PDM, and uv's unsafe strategies search, the versions
// of every private index that has the project are merged, the first index
// to list a version giving its files. PyPI is asked only when no private
// index has the project, so that a private name never reaches it; a public
// mirror such as the PyTorch index does not count as private, so PyPI's
// versions are merged with its. A version PyPI also publishes under a
// private name is what the dependency-confusion warning is about.
func (a *Adapter) lookup(ctx context.Context, name string, indexes []string, merge bool) lookupResult {
	var hosts []string
	var pages []*projectPage
	from := ""
	private := false
	for _, index := range indexes {
		if merge && private && publicIndex(index) {
			continue
		}
		page, err := a.page(ctx, pageKey{index, name})
		var nf *notFound
		if errors.As(err, &nf) {
			hosts = append(hosts, nf.host)
			continue
		}
		if !merge || err != nil {
			return lookupResult{page, index, err}
		}
		if from == "" {
			from = index
		}
		pages = append(pages, page)
		private = private || !publicMirror(index)
	}
	if len(pages) > 0 {
		return lookupResult{mergePages(pages), from, nil}
	}
	return lookupResult{err: &notFound{name, strings.Join(hosts, " or ")}}
}

// mergePages combines one project's pages from several indexes: every
// version any lists, each with the files and yanked state of the first
// page that lists it.
func mergePages(pages []*projectPage) *projectPage {
	if len(pages) == 1 {
		return pages[0]
	}
	out := &projectPage{yanked: map[string]string{}, status: pages[0].status, statusReason: pages[0].statusReason}
	seen := map[string]bool{}
	for _, p := range pages {
		var added []string
		for _, v := range p.versions {
			key := v.String()
			if seen[key] {
				continue
			}
			seen[key] = true
			added = append(added, key)
			out.versions = append(out.versions, v)
			if reason, ok := p.yanked[key]; ok {
				out.yanked[key] = reason
			}
		}
		mine := map[string]bool{}
		for _, k := range added {
			mine[k] = true
		}
		for _, f := range p.files {
			if mine[f.version] {
				out.files = append(out.files, f)
			}
		}
	}
	sort.Slice(out.versions, func(i, j int) bool { return CompareVersions(out.versions[i], out.versions[j]) < 0 })
	return out
}

func (a *Adapter) Assess(ctx context.Context, projects []ecosystem.Project, emit func(project, dep int, assessment ecosystem.Assessment)) {
	out := a.assessAll(ctx, projects)
	if !ecosystem.FollowsUp(ctx) && !ecosystem.AdvisoriesOnly(ctx) {
		wait, cancel := context.WithTimeout(ctx, limitsWait)
		a.learnLimits(wait, projects, out)
		cancel()
	}
	ecosystem.EmitAll(out, emit)
}

// assessAll is Assess's answers for every dependency at once: result[i][j]
// describes projects[i].Dependencies[j].
func (a *Adapter) assessAll(ctx context.Context, projects []ecosystem.Project) [][]ecosystem.Assessment {
	out := make([][]ecosystem.Assessment, len(projects))
	cands := make([][][]string, len(projects))
	rules := make([]projectRules, len(projects))
	jobs := map[string]*lookupResult{}
	jobKey := func(name string, indexes []string, merge bool) string {
		m := "first"
		if merge {
			m = "merge"
		}
		return m + "\x00" + name + "\x00" + strings.Join(indexes, "\x00")
	}
	for i, project := range projects {
		out[i] = make([]ecosystem.Assessment, len(project.Dependencies))
		cands[i] = make([][]string, len(project.Dependencies))
		rules[i] = a.rulesFor(project)
		for j, dep := range project.Dependencies {
			out[i][j].Advisories = []ecosystem.Advisory{}
			if dep.Source != "" {
				cands[i][j] = a.candidates(project, dep)
				jobs[jobKey(normalize(dep.Name), cands[i][j], rules[i].merge)] = &lookupResult{}
			}
		}
	}

	var advisories sync.WaitGroup
	advisories.Add(1)
	go func() {
		defer advisories.Done()
		a.assessAdvisories(ctx, projects, cands, out, false)
	}()

	sem := make(chan struct{}, maxConcurrentFetches)
	var wg sync.WaitGroup
	for key, r := range jobs {
		mode, rest, _ := strings.Cut(key, "\x00")
		name, rest, _ := strings.Cut(rest, "\x00")
		indexes, merge := strings.Split(rest, "\x00"), mode == "merge"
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
			*r = a.lookup(ctx, name, indexes, merge)
		}(r)
	}
	wg.Wait()
	advisories.Wait()

	lists := versionLists{}
	for i, project := range projects {
		for j, dep := range project.Dependencies {
			if dep.Source == "" {
				continue
			}
			r := jobs[jobKey(normalize(dep.Name), cands[i][j], rules[i].merge)]
			if r.err != nil {
				out[i][j].Err = errorText(r.err)
				continue
			}
			if r.from != dep.Source {
				out[i][j].Source = r.from
			}
			assessFromPage(&out[i][j], dep, r.page)
			out[i][j].Versions = lists.forDep(r.page, dep.Name, rules[i], yankedPin(dep, r.page, project.Tool, rules[i]))
			if pickedByTool(project, dep) {
				a.picks.Set(project, dep, ecosystem.NewestMatching(Versioning{}, dep.EffectiveSpec, out[i][j].Versions))
			}
			if dep.Resolved == "" && dep.Role != ecosystem.RoleTransitive {
				newest := ecosystem.NewestMatching(Versioning{}, dep.EffectiveSpec, out[i][j].Versions)
				if resolvedApart(dep) {
					// Every build takes the newest version allowed, so the
					// project is at it.
					out[i][j].Resolved = newest
				} else {
					out[i][j].AdvisoryVersion = newest
				}
			}
		}
	}
	a.assessAdvisories(ctx, projects, cands, out, true)
	return out
}

// versionLists holds the version lists of one Assess call, so that every
// dependency on the same page under the same rules shares one list.
type versionLists map[versionsKey][]ecosystem.PublishedVersion

type versionsKey struct {
	page   *projectPage
	cutoff time.Time
	python string
	pinned string
}

// forDep is page's versions as dep's project sees them, newest first:
// yanked versions (PEP 592) and those the project's release-age limit
// (uv's exclude-newer, pip's uploaded-prior-to) leaves out are Unlisted,
// and versions whose Requires-Python excludes the lowest Python the
// project supports are Incompatible. A version whose Requires-Python
// admits it is Compatible, and one that states none stays CompatUnknown,
// which counts as compatible, as npm treats a version with no
// engines.node. A project with no Python floor shares the page's list.
// pinned is dep's yankedPin: a yanked
// release an exact pin selects, which PEP 592 allows, stays listed, still
// marked yanked in Deprecated, as Package keeps it.
func (l versionLists) forDep(page *projectPage, name string, rules projectRules, pinned string) []ecosystem.PublishedVersion {
	base, ok := l[versionsKey{page: page}]
	if !ok {
		base = publishedVersions(page)
		l[versionsKey{page: page}] = base
	}
	key := versionsKey{page: page, cutoff: rules.limit.cutoffFor(name)}
	if rules.python != nil {
		key.python = rules.python.String()
	}
	if v, err := ParseVersion(pinned); err == nil {
		if _, yanked := page.yanked[v.String()]; yanked {
			key.pinned = v.String()
		}
	}
	if key.cutoff.IsZero() && key.python == "" && key.pinned == "" {
		return base
	}
	if list, ok := l[key]; ok {
		return list
	}
	var held func(Version) bool
	if !key.cutoff.IsZero() {
		before := uploadedBefore(page, key.cutoff)
		held = func(v Version) bool { return !before(v) }
	}
	var compat func(Version) ecosystem.Compatibility
	if rules.python != nil {
		compat = pythonCompat(page, *rules.python)
	}
	var list []ecosystem.PublishedVersion
	for i, n := 0, len(page.versions); i < n; i++ {
		v := page.versions[n-1-i]
		unlisted := held != nil && held(v) && !base[i].Unlisted
		c := ecosystem.CompatUnknown
		if compat != nil {
			c = compat(v)
		}
		pinned := key.pinned != "" && v.String() == key.pinned
		if !unlisted && c == ecosystem.CompatUnknown && !pinned {
			continue
		}
		if list == nil {
			list = make([]ecosystem.PublishedVersion, len(base))
			copy(list, base)
		}
		if unlisted {
			list[i].Unlisted = true
		}
		if pinned {
			list[i].Unlisted = false
		}
		if c != ecosystem.CompatUnknown {
			list[i].Compat = c
		}
	}
	if list == nil {
		list = base
	}
	l[key] = list
	return list
}

// publishedVersions is every version page lists, newest first, with the
// upload time of its earliest file (PEP 700). A version whose every file
// is yanked is Unlisted and says why in Deprecated: pip and uv install it
// only for an exact pin.
func publishedVersions(page *projectPage) []ecosystem.PublishedVersion {
	uploaded := map[string]time.Time{}
	for _, f := range page.files {
		if t := f.uploaded; !t.IsZero() && (uploaded[f.version].IsZero() || t.Before(uploaded[f.version])) {
			uploaded[f.version] = t
		}
	}
	out := make([]ecosystem.PublishedVersion, len(page.versions))
	for i, n := 0, len(page.versions); i < n; i++ {
		v := page.versions[n-1-i]
		key := v.String()
		out[i] = ecosystem.PublishedVersion{Version: v.raw, Published: uploaded[key], Prerelease: v.IsPrerelease()}
		if reason, yanked := page.yanked[key]; yanked {
			out[i].Unlisted, out[i].Deprecated = true, "yanked"
			if reason != "" {
				out[i].Deprecated += ": " + reason
			}
		}
	}
	return out
}

// within keeps the versions keep admits, sharing the rest of the page.
func (p *projectPage) within(keep func(Version) bool) *projectPage {
	out := *p
	out.versions = nil
	for _, v := range p.versions {
		if keep(v) {
			out.versions = append(out.versions, v)
		}
	}
	return &out
}

// limited is page without the versions rules' release-age limit leaves
// out for name.
func limited(page *projectPage, name string, rules projectRules) *projectPage {
	if cutoff := rules.limit.cutoffFor(name); !cutoff.IsZero() {
		return page.within(uploadedBefore(page, cutoff))
	}
	return page
}

// supportsPython reports which versions of page install on python: those
// pythonCompat does not find Incompatible.
func supportsPython(page *projectPage, python Version) func(Version) bool {
	compat := pythonCompat(page, python)
	return func(v Version) bool { return compat(v) != ecosystem.Incompatible }
}

// pythonCompat is each version of page's compatibility with python, judged
// on its files that are not yanked, or on them all when every one is
// yanked. A version installs when one of those files has a Requires-Python
// that admits python, or states none. It is Compatible when a file states
// one that admits python, Incompatible when no file admits it, and
// CompatUnknown when the files that admit it state nothing, or the page
// lists the version without files.
func pythonCompat(page *projectPage, python Version) func(Version) ecosystem.Compatibility {
	type judged struct{ ok, stated bool }
	type verdict struct {
		files, live   bool
		all, unyanked judged
	}
	byVersion := map[string]*verdict{}
	read := map[string]judged{} // by Requires-Python, which most files share
	for _, f := range page.files {
		v := byVersion[f.version]
		if v == nil {
			v = &verdict{}
			byVersion[f.version] = v
		}
		j, seen := read[f.requiresPython]
		if !seen {
			j.ok = true
			if f.requiresPython != "" {
				if c, err := parseConstraint(f.requiresPython); err == nil {
					j.ok = c.allows(python)
					j.stated = j.ok
				}
			}
			read[f.requiresPython] = j
		}
		ok, stated := j.ok, j.stated
		v.files = true
		v.all.ok, v.all.stated = v.all.ok || ok, v.all.stated || stated
		if !f.yanked {
			v.live = true
			v.unyanked.ok, v.unyanked.stated = v.unyanked.ok || ok, v.unyanked.stated || stated
		}
	}
	return func(ver Version) ecosystem.Compatibility {
		v := byVersion[ver.String()]
		if v == nil || !v.files {
			return ecosystem.CompatUnknown
		}
		j := v.all
		if v.live {
			j = v.unyanked
		}
		switch {
		case !j.ok:
			return ecosystem.Incompatible
		case j.stated:
			return ecosystem.Compatible
		}
		return ecosystem.CompatUnknown
	}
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

// assessFromPage fills result's Deprecated and Err from dep's project page.
func assessFromPage(result *ecosystem.Assessment, dep ecosystem.Dependency, page *projectPage) {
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

// yankedPin is the yanked release an exact pin (==) in dep's spec still
// selects (PEP 592), when no release that is not yanked satisfies it, so
// that the dependency's version list keeps it listed. tool is the
// project's tool, whose rules decide the pick, and the project's
// release-age limit and lowest supported Python leave versions out, as in
// wanted. Empty when the spec is no exact pin or picks no yanked release.
func yankedPin(dep ecosystem.Dependency, page *projectPage, tool string, rules projectRules) string {
	if dep.EffectiveSpec == "" {
		return ""
	}
	c, err := parseConstraint(dep.EffectiveSpec)
	if err != nil || !c.exactPin() {
		return ""
	}
	candidates := limited(page, dep.Name, rules)
	if rules.python != nil {
		candidates = candidates.within(supportsPython(candidates, *rules.python))
	}
	v, ok := wanted(candidates, c, tool == "pip" || tool == "pip-tools")
	if !ok {
		return ""
	}
	if _, yanked := page.yanked[v.String()]; !yanked {
		return ""
	}
	return v.raw
}

// wanted is the version a new install of c picks from page. Yanked
// versions count only for an exact pin (PEP 592). pip decides whether
// pre-releases are allowed before it drops yanked versions, so a spec
// whose only final match is yanked finds nothing. uv and Poetry drop
// yanked versions first, and then fall back to a pre-release; PDM is
// assumed to as well.
func wanted(page *projectPage, c constraint, pip bool) (Version, bool) {
	isYanked := func(v Version) bool {
		_, y := page.yanked[v.String()]
		return y
	}
	var available []Version
	for _, v := range page.versions {
		if !isYanked(v) {
			available = append(available, v)
		}
	}
	if pip && !c.explicitPrerelease() {
		finals := false
		for _, v := range page.versions {
			if c.allows(v) && !v.IsPrerelease() {
				finals = true
			}
		}
		if finals {
			var kept []Version
			for _, v := range available {
				if !v.IsPrerelease() {
					kept = append(kept, v)
				}
			}
			available = kept
		}
	}
	if v, ok := best(available, c); ok {
		return v, true
	}
	if c.exactPin() {
		// PEP 592: an exact pin may still select a yanked release.
		return best(page.versions, c)
	}
	return Version{}, false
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

// publicMirror reports whether index is a public index that republishes
// PyPI projects, such as the PyTorch index. A name it has is no private
// name, so PyPI may be asked about it too, and pip merges both.
func publicMirror(index string) bool {
	switch strings.ToLower(fetch.Host(index)) {
	case "download.pytorch.org", "download-r2.pytorch.org":
		return true
	}
	return false
}

// unchecked says why a dependency is not sent to OSV, or "" when it may be.
// Only packages known to come from PyPI are: when a project can also
// resolve from another index and the lockfile does not say PyPI served the
// package, its name may be private. version is the one to ask about.
func unchecked(dep ecosystem.Dependency, version string, indexes []string) string {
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
	if version == "" {
		return ecosystem.NoVersion
	}
	if _, err := ParseVersion(version); err != nil {
		return fmt.Sprintf("not checked: %q is not a PEP 440 version", version)
	}
	return ""
}

// assessAdvisories asks OSV about the resolved version of every dependency
// known to come from PyPI, or with unlocked, about the version assessAll
// found for those without one.
func (a *Adapter) assessAdvisories(ctx context.Context, projects []ecosystem.Project, cands [][][]string, out [][]ecosystem.Assessment, unlocked bool) {
	type at struct{ i, j int }
	index := map[osv.Query]int{}
	var queries []osv.Query
	var rows [][]at
	for i, project := range projects {
		for j, dep := range project.Dependencies {
			if (dep.Resolved == "") != unlocked {
				continue
			}
			version := cmp.Or(dep.Resolved, out[i][j].Resolved, out[i][j].AdvisoryVersion)
			if reason := unchecked(dep, version, cands[i][j]); reason != "" {
				out[i][j].AdvisoryErr = reason
				continue
			}
			v, _ := ParseVersion(version)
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
