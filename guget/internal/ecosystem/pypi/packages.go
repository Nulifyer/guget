package pypi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// maxMetadataSize bounds a core metadata file or JSON API answer.
const maxMetadataSize = 32 << 20

// planFor is the index plan of a project: what Load found for it, or, for a
// project this adapter has not loaded, what loading its manifest finds now.
// It falls back to the default index.
func (a *Adapter) planFor(project ecosystem.Project) []indexRef {
	a.mu.Lock()
	refs, ok := a.plans[project.Manifest]
	a.mu.Unlock()
	if !ok && project.Manifest != "" && fileExists(project.Manifest) {
		a.Load(filepath.Dir(project.Manifest), []string{project.Manifest})
		a.mu.Lock()
		refs, ok = a.plans[project.Manifest]
		a.mu.Unlock()
	}
	if !ok || len(refs) == 0 {
		return []indexRef{{url: a.index}}
	}
	return refs
}

// indexesFor lists the indexes to ask about name, in order. A package the
// project declares is looked up where Assess looks it up: the index it is
// pinned to, or every index its tool may take it from. Any other package
// is looked up on the project's indexes with private ones first, so a
// private package is found on its own index before PyPI is asked.
func (a *Adapter) indexesFor(project ecosystem.Project, name string) []string {
	key := normalize(name)
	for _, dep := range project.Dependencies {
		if dep.Source != "" && normalize(dep.Name) == key {
			return a.candidates(project, dep)
		}
	}
	out := privateFirst(a.redactAll(urlsOf(routeRefs(a.planFor(project), name))))
	if len(out) == 0 {
		out = []string{a.source(a.index)}
	}
	return out
}

// latestOf is the highest final release that is not yanked, or the highest
// pre-release when the project has published nothing else: Assess's Latest,
// and what uv and pip pick for a requirement with no version.
func latestOf(page *projectPage) (Version, bool) {
	var latest, latestPre *Version
	for i := range page.versions {
		v := &page.versions[i]
		if _, yanked := page.yanked[v.String()]; yanked {
			continue
		}
		if v.IsPrerelease() {
			latestPre = v
		} else {
			latest = v
		}
	}
	if latest == nil {
		latest = latestPre
	}
	if latest == nil {
		return Version{}, false
	}
	return *latest, true
}

// statusText describes a PEP 792 project status, or is empty.
func statusText(page *projectPage) string {
	if page.status == "" {
		return ""
	}
	text := "project is " + page.status
	if page.statusReason != "" {
		text += ": " + page.statusReason
	}
	return text
}

// Search looks query up as an exact project name: PyPI has no search API,
// and the simple API answers only for a name it is given. The name is asked
// of the project's indexes, private ones first, and the first index that
// has it answers. A name no index has gives no result.
func (a *Adapter) Search(ctx context.Context, project ecosystem.Project, query string, limit int) ([]ecosystem.SearchResult, error) {
	name := strings.TrimSpace(query)
	if name == "" || limit == 0 {
		return []ecosystem.SearchResult{}, nil
	}
	if !validName.MatchString(name) {
		return nil, fmt.Errorf("Python package indexes have no search service, so Guget looks up an exact project name such as requests; %q is not one", name)
	}
	info, latest, err := a.packageInfo(ctx, project, name, false)
	if isNotFound(err) {
		return []ecosystem.SearchResult{}, nil
	}
	if err != nil {
		return nil, err
	}
	return []ecosystem.SearchResult{{Name: info.Name, Description: info.Description, Latest: latest, Source: info.Source, Deprecated: info.Deprecated}}, nil
}

// Package lists the versions the project's indexes offer for name, newest
// first. Like pip and uv, it leaves out yanked versions (PEP 592) unless
// the project pins or has installed one, which then stays, marked. Under
// a release-age limit (uv's exclude-newer, pip's uploaded-prior-to) it
// leaves out the versions the tool would not install yet.
// Pre-releases are marked, and each version is judged against the project's
// requires-python as Assess judges it. Times are PEP 700 upload times, the earliest
// file of each version. The description, authors, license, and links come
// from PyPI's JSON API for a package on PyPI, and from the latest
// version's core metadata (PEP 658) on any other index.
func (a *Adapter) Package(ctx context.Context, project ecosystem.Project, name string) (ecosystem.PackageInfo, error) {
	name = strings.TrimSpace(name)
	if !validName.MatchString(name) {
		return ecosystem.PackageInfo{}, fmt.Errorf("%q is not a Python project name", name)
	}
	info, _, err := a.packageInfo(ctx, project, name, true)
	return info, err
}

// packageInfo is Package, with Latest; versions says whether to list them.
func (a *Adapter) packageInfo(ctx context.Context, project ecosystem.Project, name string, versions bool) (ecosystem.PackageInfo, string, error) {
	r := a.lookup(ctx, normalize(name), a.indexesFor(project, name), a.rulesFor(project).merge)
	if r.err != nil {
		return ecosystem.PackageInfo{}, "", r.err
	}
	page := limited(r.page, name, a.rulesFor(project))
	info := ecosystem.PackageInfo{Name: name, Source: r.from, Deprecated: statusText(page), Versions: []ecosystem.PublishedVersion{}}
	latest, hasLatest := latestOf(page)

	var meta *packageMeta
	if publicIndex(r.from) {
		meta, _ = a.jsonAPI(ctx, r.from, name, "")
	} else if hasLatest {
		meta, _ = a.coreMetadata(ctx, r.from, page, latest)
	}
	if meta != nil {
		meta.fill(&info)
	}

	if versions {
		uploaded := map[string]time.Time{}
		for _, f := range page.files {
			if t := f.uploaded; !t.IsZero() && (uploaded[f.version].IsZero() || t.Before(uploaded[f.version])) {
				uploaded[f.version] = t
			}
		}
		if meta != nil {
			for v, t := range meta.uploaded {
				if uploaded[v].IsZero() {
					uploaded[v] = t
				}
			}
		}
		pinned := a.pinnedVersions(project, name)
		compat := func(Version) ecosystem.Compatibility { return ecosystem.CompatUnknown }
		if python := a.rulesFor(project).python; python != nil {
			compat = pythonCompat(page, *python)
		}
		for i := len(page.versions) - 1; i >= 0; i-- {
			v := page.versions[i]
			key := v.String()
			pv := ecosystem.PublishedVersion{Version: v.raw, Published: uploaded[key], Prerelease: v.IsPrerelease(), Compat: compat(v)}
			if reason, yanked := page.yanked[key]; yanked {
				pv.Deprecated = "yanked"
				if reason != "" {
					pv.Deprecated += ": " + reason
				}
				if !pinned[key] {
					info.LeftOut = append(info.LeftOut, pv)
					continue
				}
			}
			info.Versions = append(info.Versions, pv)
		}
		inTime := map[string]bool{}
		for _, v := range page.versions {
			inTime[v.String()] = true
		}
		for _, v := range r.page.versions {
			if !inTime[v.String()] {
				info.LeftOut = append(info.LeftOut, ecosystem.PublishedVersion{Version: v.raw, Prerelease: v.IsPrerelease()})
			}
		}
	}
	if !hasLatest {
		return info, "", nil
	}
	return info, latest.raw, nil
}

// pinnedVersions are the versions of name that project pins exactly or has
// installed, by normalized version: a yanked one is still installable then.
func (a *Adapter) pinnedVersions(project ecosystem.Project, name string) map[string]bool {
	out := map[string]bool{}
	key := normalize(name)
	for _, dep := range project.Dependencies {
		if normalize(dep.Name) != key {
			continue
		}
		if v, err := ParseVersion(dep.Resolved); err == nil {
			out[v.String()] = true
		}
		if c, err := parseConstraint(dep.EffectiveSpec); err == nil && c.exactPin() {
			if v, err := ParseVersion(c.alts[0][0].text); err == nil {
				out[v.String()] = true
			}
		}
	}
	return out
}

// Dependencies lists the requirements version of name declares
// (Requires-Dist), from PyPI's JSON API for a package on PyPI and from core
// metadata (PEP 658) elsewhere. A requirement an extra brings in has the
// extra as its Kind, one entry per extra; the others have Kind
// "dependencies". Condition is the environment marker without the extra.
func (a *Adapter) Dependencies(ctx context.Context, project ecosystem.Project, name, version string) ([]ecosystem.DeclaredDependency, error) {
	name = strings.TrimSpace(name)
	if !validName.MatchString(name) {
		return nil, fmt.Errorf("%q is not a Python project name", name)
	}
	want, err := ParseVersion(version)
	if err != nil {
		return nil, fmt.Errorf("%q is not a PEP 440 version", version)
	}
	r := a.lookup(ctx, normalize(name), a.indexesFor(project, name), a.rulesFor(project).merge)
	if r.err != nil {
		return nil, r.err
	}
	var found *Version
	for i, v := range r.page.versions {
		if CompareVersions(v, want) == 0 {
			found = &r.page.versions[i]
		}
	}
	if found == nil {
		return nil, fmt.Errorf("%s %s is not on %s", name, version, displayIndex(r.from))
	}
	var meta *packageMeta
	if publicIndex(r.from) {
		meta, err = a.jsonAPI(ctx, r.from, name, found.raw)
	} else {
		meta, err = a.coreMetadata(ctx, r.from, r.page, *found)
	}
	if err != nil {
		return nil, err
	}
	return declaredDependencies(meta.requires), nil
}

// declaredDependencies turns Requires-Dist lines into dependencies.
func declaredDependencies(lines []string) []ecosystem.DeclaredDependency {
	out := []ecosystem.DeclaredDependency{}
	for _, line := range lines {
		req, err := parseRequirement(line)
		if err != nil {
			continue
		}
		spec := req.spec
		if req.url != "" {
			spec = "@ " + req.url
		}
		extras, condition := splitExtras(req.marker)
		if len(extras) == 0 {
			extras = []string{"dependencies"}
		}
		for _, extra := range extras {
			out = append(out, ecosystem.DeclaredDependency{Name: req.name, Spec: spec, Kind: extra, Condition: condition})
		}
	}
	return out
}

// packageMeta is what a package's metadata says.
type packageMeta struct {
	name, summary, license string
	authors                []string
	repository, homepage   string
	requires               []string
	python                 string // Requires-Python
	// uploaded holds the JSON API's upload times by normalized version.
	uploaded map[string]time.Time
}

func (m *packageMeta) fill(info *ecosystem.PackageInfo) {
	if m.name != "" {
		info.Name = m.name
	}
	info.Description, info.License, info.Authors = m.summary, m.license, m.authors
	info.Repository, info.Homepage = m.repository, m.homepage
}

// jsonAPI reads PyPI's JSON API for a package, or for one version of it.
// Only PyPI is asked: other indexes do not offer it.
func (a *Adapter) jsonAPI(ctx context.Context, index, name, version string) (*packageMeta, error) {
	u, err := url.Parse(index)
	if err != nil {
		return nil, err
	}
	path := "/pypi/" + url.PathEscape(normalize(name))
	if version != "" {
		path += "/" + url.PathEscape(version)
	}
	u.Path, u.RawPath = path+"/json", ""
	req := fetch.Request{URL: u.String(), Header: http.Header{"Accept": {"application/json"}}, MaxBody: maxMetadataSize}
	body, err := fetch.Get(ctx, a.fetch, a.meta, req, func(r *fetch.Response) ([]byte, error) { return r.Body, nil })
	if err != nil {
		return nil, fmt.Errorf("%s: %w", displayIndex(index), err)
	}
	var doc struct {
		Info struct {
			Name              string            `json:"name"`
			Summary           string            `json:"summary"`
			Author            string            `json:"author"`
			AuthorEmail       string            `json:"author_email"`
			Maintainer        string            `json:"maintainer"`
			MaintainerEmail   string            `json:"maintainer_email"`
			License           string            `json:"license"`
			LicenseExpression string            `json:"license_expression"`
			HomePage          string            `json:"home_page"`
			ProjectURLs       map[string]string `json:"project_urls"`
			Classifiers       []string          `json:"classifiers"`
			RequiresDist      []string          `json:"requires_dist"`
			RequiresPython    string            `json:"requires_python"`
		} `json:"info"`
		Releases map[string][]struct {
			UploadTime string `json:"upload_time_iso_8601"`
		} `json:"releases"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("%s: unreadable metadata for %s", displayIndex(index), name)
	}
	in := doc.Info
	m := &packageMeta{name: in.Name, summary: in.Summary, requires: in.RequiresDist, python: in.RequiresPython, uploaded: map[string]time.Time{}}
	m.authors = people(in.Author, in.AuthorEmail, in.Maintainer, in.MaintainerEmail)
	m.license = licenseOf(in.LicenseExpression, in.License, in.Classifiers)
	var labeled [][2]string
	for label, link := range in.ProjectURLs {
		labeled = append(labeled, [2]string{label, link})
	}
	sort.Slice(labeled, func(i, j int) bool { return labeled[i][0] < labeled[j][0] })
	m.repository, m.homepage = links(in.HomePage, labeled)
	for raw, files := range doc.Releases {
		v, err := ParseVersion(raw)
		if err != nil {
			continue
		}
		for _, f := range files {
			if t, err := time.Parse(time.RFC3339, f.UploadTime); err == nil {
				if old, ok := m.uploaded[v.String()]; !ok || t.Before(old) {
					m.uploaded[v.String()] = t
				}
			}
		}
	}
	return m, nil
}

// coreMetadata reads version's core metadata file (PEP 658), from a wheel
// when the index has one. Credentials go only to the index's own host.
func (a *Adapter) coreMetadata(ctx context.Context, index string, page *projectPage, version Version) (*packageMeta, error) {
	var pick *distFile
	for i := range page.files {
		f := &page.files[i]
		if f.version != version.String() || !f.coreMetadata || f.url == "" {
			continue
		}
		if pick == nil || strings.HasSuffix(f.filename, ".whl") && !strings.HasSuffix(pick.filename, ".whl") {
			pick = f
		}
	}
	return a.fileMetadata(ctx, index, pick, version)
}

// fileMetadata is coreMetadata from the file pick, nil for none.
func (a *Adapter) fileMetadata(ctx context.Context, index string, pick *distFile, version Version) (*packageMeta, error) {
	if pick == nil {
		return nil, unpublishedMetadata{fmt.Errorf("%s does not publish the metadata of %s (PEP 658), and Guget does not download whole distributions to read it", displayIndex(index), version.raw)}
	}
	req := fetch.Request{URL: pick.url + ".metadata", MaxBody: maxMetadataSize}
	if fetch.Host(pick.url) == fetch.Host(index) {
		req.Auth = a.authorization(ctx, index)
	} else {
		// Files served from another host get only that host's own
		// .netrc entry, never the index's credentials or the default.
		req.Auth = a.netrcAuth(hostOf(pick.url), false)
	}
	body, err := fetch.Get(ctx, a.fetch, a.meta, req, func(r *fetch.Response) ([]byte, error) { return r.Body, nil })
	if err != nil {
		return nil, fmt.Errorf("%s: %w", displayIndex(index), err)
	}
	h := parseCoreMetadata(body)
	m := &packageMeta{name: h.get("Name"), summary: h.get("Summary"), requires: h["requires-dist"], python: h.get("Requires-Python")}
	m.authors = people(h.get("Author"), h.get("Author-email"), h.get("Maintainer"), h.get("Maintainer-email"))
	license := h.get("License")
	if strings.Contains(license, "\n") {
		license = ""
	}
	m.license = licenseOf(h.get("License-Expression"), license, h["classifier"])
	var labeled [][2]string
	for _, pu := range h["project-url"] {
		label, link, ok := strings.Cut(pu, ",")
		if ok {
			labeled = append(labeled, [2]string{strings.TrimSpace(label), strings.TrimSpace(link)})
		}
	}
	m.repository, m.homepage = links(h.get("Home-page"), labeled)
	return m, nil
}

// unpublishedMetadata is an index that does not serve a version's metadata,
// rather than one that did not answer.
type unpublishedMetadata struct{ error }

// metadataHeaders are core metadata fields by lower-case name.
type metadataHeaders map[string][]string

func (h metadataHeaders) get(name string) string {
	if v := h[strings.ToLower(name)]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// parseCoreMetadata reads the email-style headers of a METADATA file, up to
// the blank line before the description.
func parseCoreMetadata(data []byte) metadataHeaders {
	h := metadataHeaders{}
	var last string
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if line == "" {
			break
		}
		if (line[0] == ' ' || line[0] == '\t') && last != "" {
			vals := h[last]
			vals[len(vals)-1] += "\n" + strings.TrimSpace(line)
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		last = strings.ToLower(strings.TrimSpace(key))
		h[last] = append(h[last], strings.TrimSpace(value))
	}
	return h
}

// people names a package's authors and maintainers: the name fields, then
// the names (or, failing those, the addresses) in the email fields, each
// once.
func people(author, authorEmail, maintainer, maintainerEmail string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(name string) {
		name = strings.Trim(strings.TrimSpace(name), `"`)
		if name != "" && !seen[strings.ToLower(name)] {
			seen[strings.ToLower(name)] = true
			out = append(out, name)
		}
	}
	for _, pair := range [][2]string{{author, authorEmail}, {maintainer, maintainerEmail}} {
		names, emails := pair[0], pair[1]
		if names != "" {
			for _, n := range strings.Split(names, ",") {
				add(n)
			}
			continue
		}
		for _, e := range splitAddresses(emails) {
			if lt := strings.IndexByte(e, '<'); lt >= 0 {
				if n := strings.TrimSpace(e[:lt]); n != "" {
					add(n)
					continue
				}
				e = strings.Trim(e[lt:], "<> ")
			}
			add(e)
		}
	}
	return out
}

// splitAddresses splits an address list at commas outside quotes.
func splitAddresses(s string) []string {
	var out []string
	quoted, start := false, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			quoted = !quoted
		case ',':
			if !quoted {
				out = append(out, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	if rest := strings.TrimSpace(s[start:]); rest != "" {
		out = append(out, rest)
	}
	return out
}

// licenseOf is a package's license: its SPDX expression, its License field
// when that is one short line, or its license classifier.
func licenseOf(expression, license string, classifiers []string) string {
	if expression != "" {
		return expression
	}
	if license != "" && !strings.Contains(license, "\n") && len(license) <= 80 {
		return license
	}
	for _, c := range classifiers {
		if strings.HasPrefix(c, "License :: ") {
			parts := strings.Split(c, " :: ")
			return parts[len(parts)-1]
		}
	}
	return ""
}

// links picks a package's repository and homepage from its home page and
// labeled project URLs. A homepage on a code host doubles as the
// repository.
func links(homePage string, labeled [][2]string) (repository, homepage string) {
	homepage = homePage
	for _, l := range labeled {
		label := strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, strings.ToLower(l[0]))
		switch label {
		case "source", "sourcecode", "repository", "code", "github", "gitlab", "git", "sourcerepository":
			if repository == "" {
				repository = l[1]
			}
		case "homepage", "home":
			if homepage == "" {
				homepage = l[1]
			}
		}
	}
	if repository == "" && codeHost(homepage) {
		repository = homepage
	}
	if homepage == repository {
		homepage = ""
	}
	return repository, homepage
}

func codeHost(link string) bool {
	u, err := url.Parse(link)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Host) {
	case "github.com", "gitlab.com", "bitbucket.org", "codeberg.org":
		return strings.Count(strings.Trim(u.Path, "/"), "/") >= 1
	}
	return false
}

// Registries lists the indexes the project's tool uses, PyPI first, then
// the rest in the tool's order. Credentials are never returned.
func (a *Adapter) Registries(project ecosystem.Project) []ecosystem.Registry {
	refs := a.planFor(project)
	rules := a.rulesFor(project)
	var public, private []ecosystem.Registry
	seen := map[string]bool{}
	for _, ref := range refs {
		if ref.url == "" {
			continue
		}
		src := a.source(ref.url)
		if seen[src] {
			continue
		}
		seen[src] = true
		r := ecosystem.Registry{Name: ref.name, URL: src, Scope: ref.scope, ConfiguredIn: ref.from,
			Public: publicIndex(src), Authenticated: a.usable(src)}
		if r.Scope == "" {
			r.Scope = "all"
		}
		if rules.confusion != "" && !r.Public && !ref.explicit && len(ref.include) == 0 {
			// The tool takes each package from whichever of this index and
			// PyPI offers the best version.
			r.Scope += ", searched together with PyPI (dependency confusion risk)"
		}
		if r.Public {
			if r.Name == "" {
				r.Name = "pypi"
			}
			public = append(public, r)
		} else {
			private = append(private, r)
		}
	}
	return append(public, private...)
}
