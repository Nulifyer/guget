package maven

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

var _ ecosystem.PackageManager = (*Adapter)(nil)

const (
	// pomTTL is how long a fetched POM is reused. Published POMs do not
	// change; the bound only limits memory held by a long session.
	pomTTL = time.Hour
	// maxRemotePOMs bounds the POMs fetched to describe one version:
	// itself, its parents, and the BOMs it imports.
	maxRemotePOMs = 24
)

// isCoordinate reports whether query names one artifact, group:artifact.
func isCoordinate(query string) (group, artifact string, ok bool) {
	group, artifact, ok = strings.Cut(query, ":")
	return group, artifact, ok && validCoord(group) && validCoord(artifact) && !strings.Contains(artifact, ":")
}

// lookedUp is the group:artifact that query, which has a colon, names: the
// first two parts of group:artifact:version too, as a build file writes one.
func lookedUp(query string) (name string, ok bool) {
	parts := strings.Split(query, ":")
	if !validCoord(parts[0]) || !validCoord(parts[1]) || slices.ContainsFunc(parts[2:], func(part string) bool { return !validCoord(part) }) {
		return "", false
	}
	return parts[0] + ":" + parts[1], true
}

// libraryDep is a stand-in declaration of name in project, for asking the
// repositories project uses about a package it may not declare.
func libraryDep(project ecosystem.Project, name string) ecosystem.Dependency {
	kind := "compile"
	if project.Tool == "gradle" {
		kind = "implementation"
	}
	return ecosystem.Dependency{Name: name, Kind: kind}
}

// Search finds libraries. A query written group:artifact is looked up
// exactly, in the repositories project uses, as Assess asks them: it may
// name a private artifact, so no query with a colon goes to a search
// service. Any other query goes to Maven Central's search API, which knows
// Central alone; private repositories (Nexus, Artifactory) have no search
// API guget can rely on.
func (a *Adapter) Search(ctx context.Context, project ecosystem.Project, query string, limit int) ([]ecosystem.SearchResult, error) {
	ctx = withProxy(ctx, a.proxyFor(project))
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("type a search term, or group:artifact to look up one package")
	}
	if limit <= 0 {
		limit = 20
	}
	if strings.Contains(query, ":") {
		name, ok := lookedUp(query)
		if !ok {
			return nil, errors.New("a query with a colon looks up one package; type it as group:artifact")
		}
		info, err := a.Package(ctx, project, name)
		switch {
		case err != nil && errors.Is(err, errNotFound):
			return []ecosystem.SearchResult{}, nil
		case err != nil:
			return nil, err
		}
		r := ecosystem.SearchResult{Name: info.Name, Description: info.Description, Source: info.Source, Deprecated: info.Deprecated}
		r.Latest = latestOf(info.Versions)
		return []ecosystem.SearchResult{r}, nil
	}
	if !a.usesCentral(project) {
		return nil, errors.New("this build does not use Maven Central, and its repositories have no search service guget can use; type group:artifact to look up one package")
	}
	u := a.search + "?q=" + url.QueryEscape(query) + "&rows=" + strconv.Itoa(min(limit, 200)) + "&wt=json"
	resp, err := a.fetch.Do(ctx, fetch.Request{URL: u, Header: http.Header{"Accept": {"application/json"}}, MaxBody: 8 << 20})
	if err != nil {
		return nil, err
	}
	var body struct {
		Response struct {
			Docs []struct {
				ID            string `json:"id"`
				G             string `json:"g"`
				A             string `json:"a"`
				LatestVersion string `json:"latestVersion"`
			} `json:"docs"`
		} `json:"response"`
	}
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		return nil, fmt.Errorf("%s: malformed search response", fetch.Host(a.search))
	}
	out := []ecosystem.SearchResult{}
	for _, d := range body.Response.Docs {
		name := d.ID
		if d.G != "" && d.A != "" {
			name = d.G + ":" + d.A
		}
		if name == "" {
			continue
		}
		out = append(out, ecosystem.SearchResult{Name: name, Latest: d.LatestVersion, Source: a.central})
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

// latestOf is the newest stable version of a newest-first list, or the
// newest of any kind when none is stable.
func latestOf(versions []ecosystem.PublishedVersion) string {
	for _, v := range versions {
		if !v.Prerelease {
			return v.Version
		}
	}
	if len(versions) > 0 {
		return versions[0].Version
	}
	return ""
}

// usesCentral reports whether project resolves libraries from Maven
// Central: a Maven project does, through the super POM, unless a private
// mirror or repository stands in for it; a Gradle build does when it
// declares mavenCentral() or Central's URL.
func (a *Adapter) usesCentral(project ecosystem.Project) bool {
	if project.Tool != "gradle" {
		return slices.ContainsFunc(a.Registries(project), func(r ecosystem.Registry) bool {
			return r.URL == a.central && !strings.HasPrefix(r.Scope, "plugins")
		})
	}
	a.mu.Lock()
	pr := a.repos[project.Manifest]
	a.mu.Unlock()
	for _, r := range pr.libs {
		if a.urlOf(r) == a.central {
			return true
		}
	}
	return false
}

// errNotFound marks a package no repository has.
var errNotFound = ecosystem.ErrPackageNotFound

type notFoundError struct{ msg string }

func (e *notFoundError) Error() string        { return e.msg }
func (e *notFoundError) Is(target error) bool { return target == errNotFound }

// packageRepos are the repositories project asks for name, in order, and
// the group and artifact its versions are listed under.
func (a *Adapter) packageRepos(project ecosystem.Project, name string) (group, artifact string, repos []string, err error) {
	dep := libraryDep(project, name)
	group, artifact, plugin := artifactOf(dep)
	if plugin && project.Tool != "gradle" {
		return "", "", nil, fmt.Errorf("%q is not a Maven package name; write it as group:artifact", name)
	}
	if !validCoord(group) || !validCoord(artifact) {
		return "", "", nil, fmt.Errorf("%q is not a package name; write it as group:artifact", name)
	}
	if plugin {
		dep.Kind = "plugin"
	}
	repos = a.reposFor(dep, project, plugin)
	if len(repos) == 0 {
		return "", "", nil, errors.New(a.noRepository(dep, project, plugin))
	}
	return group, artifact, repos, nil
}

// Package lists the versions the repositories project uses publish for
// name, newest first, from the repositories Assess reads them from
// (lookup). Description, license, authors, and source
// repository come from the POM of the newest stable version and its
// parents. A Gradle plugin id is looked up through its marker artifact.
func (a *Adapter) Package(ctx context.Context, project ecosystem.Project, name string) (ecosystem.PackageInfo, error) {
	ctx = withProxy(ctx, a.proxyFor(project))
	group, artifact, repos, err := a.packageRepos(project, name)
	if err != nil {
		return ecosystem.PackageInfo{}, err
	}
	creds := a.credsFor(project)
	found, err := a.lookup(ctx, group, artifact, repos, creds)
	if err != nil {
		if errors.Is(err, errNotFound) {
			return ecosystem.PackageInfo{}, &notFoundError{fmt.Sprintf("%s not found in %s", name, repoList(repos))}
		}
		return ecosystem.PackageInfo{}, err
	}
	info := ecosystem.PackageInfo{Name: name, Versions: publishedVersions(found.versions), Unanswered: found.unanswered}
	latest := latestOf(info.Versions)
	repo := found.repoOf(latest)
	info.Source = repo
	a.noteAnswered(name, repo)
	if latest == "" {
		return info, nil
	}
	set, p, err := a.remotePOM(ctx, []string{repo}, creds, group, artifact, latest)
	if err != nil {
		// The listing stands without the POM's details.
		return info, nil
	}
	describe(&info, set, p)
	return info, nil
}

func repoList(repos []string) string {
	var labels []string
	for _, r := range repos {
		labels = appendUnique(labels, repoLabel(r))
	}
	return strings.Join(labels, ", ")
}

// publishedVersions sorts a maven-metadata.xml listing newest first.
func publishedVersions(versions []string) []ecosystem.PublishedVersion {
	sorted := slices.Clone(versions)
	slices.SortStableFunc(sorted, func(x, y string) int { return compareVersions(y, x) })
	out := make([]ecosystem.PublishedVersion, 0, len(sorted))
	seen := map[string]bool{}
	for _, v := range sorted {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, ecosystem.PublishedVersion{Version: v, Prerelease: isPrerelease(v)})
	}
	return out
}

// describe fills info from a version's POM: its own description (or name)
// and URL, and the licenses, developers, and SCM URL of the nearest POM in
// its parent chain that declares them. Maven appends the artifactId to an
// inherited SCM URL; guget keeps the parent's, which names the repository.
func describe(info *ecosystem.PackageInfo, set *pomSet, p *pomFile) {
	text := func(q *pomFile, names ...string) string {
		v := set.interpolate(p, q.root.path(names...).textOrEmpty())
		if strings.Contains(v, "${") {
			return ""
		}
		return strings.Join(strings.Fields(v), " ")
	}
	info.Description = text(p, "description")
	if info.Description == "" {
		info.Description = text(p, "name")
	}
	info.Homepage = cleanLink(text(p, "url"))
	for _, q := range set.chain(p) {
		if info.License == "" {
			var names []string
			for _, l := range q.root.path("licenses").all("license") {
				if n := strings.TrimSpace(l.childText("name")); n != "" {
					names = append(names, n)
				}
			}
			info.License = strings.Join(names, ", ")
		}
		if len(info.Authors) == 0 {
			for _, d := range q.root.path("developers").all("developer") {
				n := strings.TrimSpace(d.childText("name"))
				if n == "" {
					n = strings.TrimSpace(d.childText("id"))
				}
				if n != "" {
					info.Authors = appendUnique(info.Authors, n)
				}
			}
		}
		if info.Repository == "" {
			info.Repository = cleanLink(text(q, "scm", "url"))
		}
	}
	if info.Homepage == info.Repository {
		info.Homepage = ""
	}
	info.Deprecated = relocation(p)
}

// relocation describes the <relocation> p's distributionManagement
// declares, naming the new coordinates, or is empty. Maven follows it with
// a warning; a missing groupId, artifactId, or version keeps p's own.
func relocation(p *pomFile) string {
	r := p.root.path("distributionManagement", "relocation")
	if r == nil {
		return ""
	}
	g, art, v := r.childText("groupId"), r.childText("artifactId"), r.childText("version")
	if g == "" {
		g = p.group()
	}
	if art == "" {
		art = p.artifactID
	}
	to := g + ":" + art
	if v != "" {
		to += ":" + v
	}
	out := "relocated to " + to
	if msg := strings.TrimSpace(r.childText("message")); msg != "" {
		out += ": " + msg
	}
	return out
}

func (n *xmlNode) textOrEmpty() string {
	if n == nil {
		return ""
	}
	return n.text
}

// cleanLink keeps an http(s) URL, without credentials.
func cleanLink(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	u.User = nil
	return u.String()
}

// pomURL is where repo keeps the POM of group:artifact:version.
func pomURL(repo, group, artifact, version string) string {
	return repo + strings.ReplaceAll(group, ".", "/") + "/" + artifact + "/" + version + "/" + artifact + "-" + version + ".pom"
}

// getPOM fetches the POM of group:artifact:version from the first of repos
// that has it, with the credential creds holds for that repository.
func (a *Adapter) getPOM(ctx context.Context, repos []string, creds map[string]*credential, group, artifact, version string) (*pomFile, string, error) {
	var firstErr error
	for _, repo := range repos {
		u := pomURL(repo, group, artifact, version)
		req := fetch.Request{URL: u, Header: http.Header{"Accept": {"application/xml, text/xml;q=0.9, */*;q=0.5"}}, MaxBody: maxMetadataSize}
		ctx := a.credIn(creds, repo).apply(ctx, &req)
		data, err := a.poms.Get(ctx, cacheKey(req), func(ctx context.Context, _ *[]byte) ([]byte, error) {
			if data := localFile(ctx, group, artifact, version, artifact+"-"+version+".pom"); data != nil {
				return data, nil
			}
			resp, err := a.fetch.Do(ctx, req)
			switch {
			case fetch.IsNotFound(err):
				return nil, nil
			case err != nil:
				return nil, err
			}
			return resp.Body, nil
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil, "", ctx.Err()
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if data == nil {
			continue
		}
		p, err := parsePOM(u, data)
		if err != nil {
			return nil, "", fmt.Errorf("%s: malformed POM for %s:%s:%s (%w)", repoLabel(repo), group, artifact, version, errBadPOM)
		}
		return p, repo, nil
	}
	if firstErr != nil {
		return nil, "", firstErr
	}
	if len(repos) == 0 {
		return nil, "", &notFoundError{fmt.Sprintf("%s:%s:%s not looked up: guget finds no repository for it in this build", group, artifact, version)}
	}
	return nil, "", &notFoundError{fmt.Sprintf("%s:%s:%s not found in %s", group, artifact, version, repoList(repos))}
}

// remotePOM fetches a version's POM and the parents it can find in the
// same repositories, as a pomSet whose properties and managed versions
// resolve the way Maven's model builder does for the parts guget shows.
func (a *Adapter) remotePOM(ctx context.Context, repos []string, creds map[string]*credential, group, artifact, version string) (*pomSet, *pomFile, error) {
	p, _, err := a.getPOM(ctx, repos, creds, group, artifact, version)
	if err != nil {
		return nil, nil, err
	}
	set := newPomSet("")
	set.remote = true
	set.files[p.path] = p
	a.addParents(ctx, set, repos, creds, p, maxRemotePOMs)
	return set, p, nil
}

// addParents fetches p's parent chain into set, at most budget POMs, and
// returns how many it fetched. A parent that cannot be fetched ends the
// chain; what was read still resolves.
func (a *Adapter) addParents(ctx context.Context, set *pomSet, repos []string, creds map[string]*credential, p *pomFile, budget int) int {
	n := 0
	for q := p; q.parent != nil && n < budget; n++ {
		key := q.parent.groupID + ":" + q.parent.artifactID
		if set.byCoord[key] != nil || q.parent.version == "" || strings.Contains(q.parent.version, "${") {
			break
		}
		parent, _, err := a.getPOM(ctx, repos, creds, q.parent.groupID, q.parent.artifactID, q.parent.version)
		if err != nil {
			break
		}
		set.files[parent.path] = parent
		set.byCoord[key] = parent
		q = parent
	}
	return n
}

// dependencyNodes are the <dependency> elements of p's <dependencies>.
func dependencyNodes(p *pomFile) []*xmlNode { return p.root.path("dependencies").all("dependency") }

// Dependencies lists what group:artifact:version declares in its POM's
// <dependencies>, with the scope as Kind and "optional" as Condition. A
// version written as a property is shown resolved through the POM and its
// parents; a missing version is looked up in their dependencyManagement and
// the BOMs they import. Nothing is resolved transitively.
func (a *Adapter) Dependencies(ctx context.Context, project ecosystem.Project, name, version string) ([]ecosystem.DeclaredDependency, error) {
	ctx = withProxy(ctx, a.proxyFor(project))
	group, artifact, repos, err := a.packageRepos(project, name)
	if err != nil {
		return nil, err
	}
	if !isPlainVersion(version) {
		return nil, fmt.Errorf("%q is not a version", version)
	}
	creds := a.credsFor(project)
	set, p, err := a.remotePOM(ctx, repos, creds, group, artifact, version)
	if err != nil {
		return nil, err
	}
	budget := maxRemotePOMs - len(set.files)
	var boms []*bomSet
	bomsRead := false
	out := []ecosystem.DeclaredDependency{}
	for _, n := range dependencyNodes(p) {
		g := set.interpolate(p, n.childText("groupId"))
		art := set.interpolate(p, n.childText("artifactId"))
		if g == "" || art == "" {
			continue
		}
		d := ecosystem.DeclaredDependency{Name: g + ":" + art, Kind: n.childText("scope")}
		if raw := n.childText("version"); raw != "" {
			d.Spec = set.interpolate(p, raw)
		} else {
			decl := pomDecl{group: g, artifact: art, kind: "compile"}
			info, _ := set.managedVersion(p, decl)
			d.Spec = info.effective
			if d.Spec == "" {
				if !bomsRead {
					boms = a.importedBOMs(ctx, set, p, repos, creds, &budget, 0)
					bomsRead = true
				}
				d.Spec = managedByBOM(boms, d.Name)
			}
		}
		if d.Kind == "" {
			// A scope managed for the artifact applies; compile otherwise.
			d.Kind = managedScope(set, p, d.Name)
		}
		if strings.EqualFold(n.childText("optional"), "true") {
			d.Condition = "optional"
		}
		out = append(out, d)
	}
	return out, nil
}

// managedScope is the scope p's dependencyManagement chain gives name, or
// compile.
func managedScope(set *pomSet, p *pomFile, name string) string {
	for _, q := range set.chain(p) {
		for _, n := range q.root.path("dependencyManagement", "dependencies").all("dependency") {
			if set.interpolate(p, n.childText("groupId"))+":"+set.interpolate(p, n.childText("artifactId")) == name {
				if s := n.childText("scope"); s != "" && s != "import" {
					return s
				}
			}
		}
	}
	return "compile"
}

// bomSet is an imported BOM with its parents.
type bomSet struct {
	set *pomSet
	p   *pomFile
}

// importedBOMs fetches the BOMs p's chain imports (scope import in
// dependencyManagement), and the BOMs they import, depth first in
// declaration order as Maven applies them, within budget.
func (a *Adapter) importedBOMs(ctx context.Context, set *pomSet, p *pomFile, repos []string, creds map[string]*credential, budget *int, depth int) []*bomSet {
	if depth > 3 {
		return nil
	}
	var out []*bomSet
	for _, q := range set.chain(p) {
		for _, n := range q.root.path("dependencyManagement", "dependencies").all("dependency") {
			if n.childText("scope") != "import" || *budget <= 0 {
				continue
			}
			g := set.interpolate(p, n.childText("groupId"))
			art := set.interpolate(p, n.childText("artifactId"))
			v := set.interpolate(p, n.childText("version"))
			if !isPlainVersion(v) || g == "" || art == "" {
				continue
			}
			bp, _, err := a.getPOM(ctx, repos, creds, g, art, v)
			*budget--
			if err != nil {
				continue
			}
			bs := newPomSet("")
			bs.remote = true
			bs.files[bp.path] = bp
			*budget -= a.addParents(ctx, bs, repos, creds, bp, *budget)
			out = append(out, &bomSet{bs, bp})
			out = append(out, a.importedBOMs(ctx, bs, bp, repos, creds, budget, depth+1)...)
		}
	}
	return out
}

// managedByBOM is the version the first BOM managing name gives it.
func managedByBOM(boms []*bomSet, name string) string {
	for _, b := range boms {
		for _, q := range b.set.chain(b.p) {
			for _, n := range q.root.path("dependencyManagement", "dependencies").all("dependency") {
				if n.childText("scope") == "import" {
					continue
				}
				if b.set.interpolate(b.p, n.childText("groupId"))+":"+b.set.interpolate(b.p, n.childText("artifactId")) != name {
					continue
				}
				if v := b.set.interpolate(b.p, n.childText("version")); v != "" {
					return v
				}
			}
		}
	}
	return ""
}

// Registries lists the repositories project uses, public first: for Maven,
// the POM's <repositories> and <pluginRepositories> and their parents',
// then Central, which every POM inherits, each replaced by the settings.xml
// mirror that serves it; for Gradle, the repositories the build scripts
// and settings declare, with their content filters. A repository is marked
// authenticated when guget has credentials for it, from a settings.xml
// <server> or the build script's credentials block.
func (a *Adapter) Registries(project ecosystem.Project) []ecosystem.Registry {
	a.mu.Lock()
	pr := a.repos[project.Manifest]
	a.mu.Unlock()
	creds := a.credsFor(project)
	maven := project.Tool != "gradle"
	type entry struct {
		reg          ecosystem.Registry
		libs, plugin bool
		filter       string
	}
	var entries []*entry
	byURL := map[string]*entry{}
	var mirrors []mirror
	if maven {
		mirrors = a.mavenMirrors()
	}
	add := func(r repoRef, plugin bool) {
		u := a.urlOf(r)
		if u == "" {
			return
		}
		reg := ecosystem.Registry{Name: r.id, URL: u, ConfiguredIn: pr.from[r]}
		if m := matchMirror(mirrors, r.id, u); m != nil {
			reg = ecosystem.Registry{Name: m.id, URL: m.url, ConfiguredIn: m.from}
		}
		if reg.Name == "" {
			reg.Name = r.id
		}
		key := reg.URL + "\x00" + r.content
		e := byURL[key]
		if e == nil {
			e = &entry{reg: reg, filter: describeContent(r.content)}
			byURL[key] = e
			entries = append(entries, e)
		}
		if plugin {
			e.plugin = true
		} else {
			e.libs = true
		}
	}
	for _, r := range pr.libs {
		add(r, false)
	}
	plugins := pr.plugins
	switch {
	case maven:
		overrides := false
		for _, r := range pr.libs {
			overrides = overrides || (r.id == idCentral && r.url != "")
		}
		if !overrides {
			add(repoRef{id: idCentral}, false)
		}
		for _, r := range plugins {
			add(r, true)
		}
		overrides = false
		for _, r := range plugins {
			overrides = overrides || (r.id == idCentral && r.url != "")
		}
		if !overrides {
			add(repoRef{id: idCentral}, true)
		}
	default:
		if len(plugins) == 0 {
			plugins = []repoRef{{id: idPortal}}
		}
		for _, r := range plugins {
			add(r, true)
		}
		// buildscript repositories serve the build's own classpath.
		for _, r := range pr.script {
			add(r, true)
		}
	}
	out := make([]ecosystem.Registry, 0, len(entries))
	for _, e := range entries {
		reg := e.reg
		switch {
		case e.libs && e.plugin:
			reg.Scope = "all"
		case e.plugin:
			reg.Scope = "plugins"
		default:
			reg.Scope = "libraries"
		}
		if e.filter != "" {
			reg.Scope += " (" + e.filter + ")"
		}
		reg.Public = a.public(reg.URL)
		reg.Authenticated = a.credIn(creds, reg.URL) != nil
		out = append(out, reg)
	}
	slices.SortStableFunc(out, func(x, y ecosystem.Registry) int {
		switch {
		case x.Public == y.Public:
			return 0
		case x.Public:
			return -1
		}
		return 1
	})
	return out
}

// describeContent renders a Gradle content filter for display:
// "includeGroup com.corp, excludeModule g:a".
func describeContent(content string) string {
	if content == "" {
		return ""
	}
	var parts []string
	for _, line := range strings.Split(content, "\n") {
		args := strings.Split(line, "\x00")
		parts = append(parts, args[0]+" "+strings.Join(args[1:], ":"))
	}
	return strings.Join(parts, ", ")
}

// mavenScopes are the scopes guget adds a Maven dependency in: compile
// (the default, written without a <scope>), test, provided, runtime.
var mavenScopes = []string{"compile", "test", "provided", "runtime"}

// addKinds are Maven scopes for a POM, and Gradle configurations for a
// build script: implementation, api where the java-library or Android
// library plugin provides it, testImplementation, compileOnly, runtimeOnly.
// AddPlaces are addKinds in project's POM or build script.
func (a *Adapter) AddPlaces(project ecosystem.Project) []ecosystem.AddPlace {
	return ecosystem.PlacesIn(project.Manifest, a.addKinds(project)...)
}

func (a *Adapter) addKinds(project ecosystem.Project) []string {
	if project.Tool != "gradle" {
		return slices.Clone(mavenScopes)
	}
	kinds := []string{"implementation"}
	if hasAPIConfiguration(project.Manifest) {
		kinds = append(kinds, "api")
	}
	return append(kinds, "testImplementation", "compileOnly", "runtimeOnly")
}
