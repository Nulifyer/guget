package maven

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

const (
	// maxInFlight bounds simultaneous requests to each repository host,
	// as Maven's own five download threads do; Maven Central rate-limits
	// aggressive clients.
	maxInFlight     = 5
	maxMetadataSize = 16 << 20
	// metadataTTL is how long a repository's answer is reused.
	metadataTTL = 20 * time.Minute
)

// metaResult is one repository's answer for one artifact: the versions it
// lists, or found false when it does not have the artifact.
type metaResult struct {
	versions []string
	found    bool
}

// metadata returns the versions repo lists for group:artifact. found is
// false when the repository does not have the artifact. Callers asking at
// once share one request; an answer, including "not found", is reused for
// metadataTTL, and a failure is not kept. cred, when not nil, is the
// repository's credential.
func (a *Adapter) metadata(ctx context.Context, repo, group, artifact string, cred *credential) ([]string, bool, error) {
	req := fetch.Request{
		URL:     repo + strings.ReplaceAll(group, ".", "/") + "/" + artifact + "/maven-metadata.xml",
		Header:  http.Header{"Accept": {"application/xml, text/xml;q=0.9, */*;q=0.5"}},
		MaxBody: maxMetadataSize,
	}
	ctx = cred.apply(ctx, &req)
	r, err := a.meta.Get(ctx, cacheKey(req), func(ctx context.Context, _ *metaResult) (metaResult, error) {
		return a.fetchMetadata(ctx, req, repo, group, artifact, cred != nil)
	})
	return r.versions, r.found, err
}

type mavenMetadata struct {
	XMLName  xml.Name
	Versions []string `xml:"versioning>versions>version"`
}

// parseMetadata reads the versions a maven-metadata.xml lists. The Plugin
// Portal declares encoding='US-ASCII'; Latin-1 and Windows-1252 are read
// too. A document whose root is not <metadata>, such as a login page's
// HTML, is not one.
func parseMetadata(data []byte) ([]string, error) {
	text, _, err := toUTF8(data)
	if err != nil {
		return nil, err
	}
	var meta mavenMetadata
	if err := newXMLDecoder(text).Decode(&meta); err != nil {
		return nil, err
	}
	if meta.XMLName.Local != "metadata" {
		return nil, fmt.Errorf("root element <%s>, not <metadata>", meta.XMLName.Local)
	}
	for i, v := range meta.Versions {
		meta.Versions[i] = strings.TrimSpace(v)
	}
	return meta.Versions, nil
}

// fetchMetadata asks repo for group:artifact's maven-metadata.xml. sent
// says whether the request carries the repository's credentials.
func (a *Adapter) fetchMetadata(ctx context.Context, req fetch.Request, repo, group, artifact string, sent bool) (metaResult, error) {
	resp, err := a.fetch.Do(ctx, req)
	switch {
	case fetch.IsNotFound(err):
		return metaResult{}, nil
	case err != nil:
		return metaResult{}, accessProblem(err, sent) // the context's error, or "host: reason"
	}
	versions, err := parseMetadata(resp.Body)
	if err != nil {
		return metaResult{}, fmt.Errorf("%s: unreadable answer for %s:%s", repoLabel(repo), group, artifact)
	}
	return metaResult{versions: versions, found: true}, nil
}

// accessProblem is a 401 or 403 as every ecosystem words it: "host: 401
// Unauthorized (credentials missing)" when none were sent, "(credentials
// refused)" when they were. Other errors are returned as they are.
func accessProblem(err error, sent bool) error {
	var fe *fetch.Error
	if !errors.As(err, &fe) || fe.StatusCode != http.StatusUnauthorized && fe.StatusCode != http.StatusForbidden {
		return err
	}
	noted := *fe
	noted.Reason += " (credentials missing)"
	if sent {
		noted.Reason = fe.Reason + " (credentials refused)"
	}
	return &noted
}

// repoLabel names a repository in messages: its host.
func repoLabel(repo string) string { return fetch.Host(repo) }

// listing is what the repositories of a build list for one artifact.
type listing struct {
	versions []string
	// repo is the first repository that has the artifact, and from the
	// repository of each version only a later one lists.
	repo string
	from map[string]string
	// unanswered are the other repositories that failed, whose versions
	// may be missing: those asked before repo, and later public ones.
	unanswered []ecosystem.SourceProblem
}

// repoOf is the repository to read version's files from.
func (l listing) repoOf(version string) string {
	if repo, ok := l.from[version]; ok {
		return repo
	}
	return l.repo
}

// lookup asks each repository in turn for group:artifact until one has it.
// When that is a public repository, the other public ones are asked too and
// their versions added, as Gradle merges the listings of every repository
// for a dynamic version: KSP's early versions are in Google's repository
// and the later ones in Maven Central. An artifact a private repository
// has is asked for nowhere else, so that its name stays private. creds
// holds the credential of each repository that has one. A repository that
// fails before one that answers is kept in unanswered: Maven would have
// taken its versions had it answered.
func (a *Adapter) lookup(ctx context.Context, group, artifact string, repos []string, creds map[string]*credential) (listing, error) {
	var firstErr error
	var failed []ecosystem.SourceProblem
	for i, repo := range repos {
		versions, found, err := a.metadata(ctx, repo, group, artifact, a.credIn(creds, repo))
		if err != nil {
			if ctx.Err() != nil {
				return listing{}, ctx.Err()
			}
			if firstErr == nil {
				firstErr = err
			}
			failed = append(failed, ecosystem.SourceProblem{Source: repo, Err: err.Error()})
			continue
		}
		if found {
			l := listing{versions: versions, repo: repo, unanswered: failed}
			if a.public(repo) {
				err = a.addPublic(ctx, &l, group, artifact, repos[i+1:], creds)
			}
			return l, err
		}
	}
	if firstErr != nil {
		return listing{}, firstErr
	}
	return listing{}, &notFoundError{fmt.Sprintf("%s:%s not found in %s", group, artifact, repoList(repos))}
}

// addPublic adds to l the versions the public repositories among repos
// list for group:artifact. It fails only when ctx ends.
func (a *Adapter) addPublic(ctx context.Context, l *listing, group, artifact string, repos []string, creds map[string]*credential) error {
	var seen map[string]bool
	for _, repo := range repos {
		if !a.public(repo) {
			continue
		}
		versions, found, err := a.metadata(ctx, repo, group, artifact, a.credIn(creds, repo))
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			l.unanswered = append(l.unanswered, ecosystem.SourceProblem{Source: repo, Err: err.Error()})
			continue
		case !found:
			continue
		}
		if seen == nil {
			seen = make(map[string]bool, len(l.versions))
			for _, v := range l.versions {
				seen[v] = true
			}
			l.from = map[string]string{}
			l.versions = slices.Clone(l.versions) // the cache's
		}
		for _, v := range versions {
			if !seen[v] {
				seen[v] = true
				l.versions = append(l.versions, v)
				l.from[v] = repo
			}
		}
	}
	return nil
}

// public reports whether repo is one of the public repositories. Only
// artifacts they answered for are sent to OSV: an artifact found only in a
// repository the project declares (a company Nexus or Artifactory) has
// coordinates that may be private.
func (a *Adapter) public(repo string) bool {
	return repo == a.central || repo == a.google || repo == a.portal
}

// artifactOf is the artifact a dependency's versions are listed under: its
// group:artifact, or a Gradle plugin's marker artifact {id}:{id}.gradle.plugin.
func artifactOf(dep ecosystem.Dependency) (group, artifact string, plugin bool) {
	if g, a, ok := strings.Cut(dep.Name, ":"); ok {
		return g, a, false
	}
	return dep.Name, dep.Name + ".gradle.plugin", true
}

// flavour is a version's trailing variant qualifier, which picks a build of
// the same release rather than marking a prerelease: "android" in Guava's
// 33.3.0-android, "jre11" in mssql-jdbc's 12.6.1.jre11. It is empty for
// plain versions, prereleases, and release markers (Final, GA, SP1).
func flavour(v string) string {
	at := strings.LastIndexAny(v, ".-")
	if at <= 0 || at == len(v)-1 {
		return ""
	}
	tok := strings.ToLower(v[at+1:])
	if !(tok[0] >= 'a' && tok[0] <= 'z') || isPrerelease("1-"+tok) {
		return ""
	}
	if _, ok := qualifierAliases[tok]; ok || tok == "sp" || (strings.HasPrefix(tok, "sp") && isDigit(tok[2])) {
		return ""
	}
	return tok
}

// keepFlavour is list with every version of another flavour than f marked
// Unlisted, with the reason, so that u stays on the build the project
// uses: an Android build of Guava is not updated to the JRE build. It is
// list itself when f is empty or no version has f.
func keepFlavour(list []ecosystem.PublishedVersion, f string) []ecosystem.PublishedVersion {
	if f == "" || !slices.ContainsFunc(list, func(pv ecosystem.PublishedVersion) bool { return flavour(pv.Version) == f }) {
		return list
	}
	out := slices.Clone(list)
	for i := range out {
		if flavour(out[i].Version) != f && !out[i].Unlisted {
			out[i].Unlisted = true
			out[i].Reason = fmt.Sprintf("%s is not the %s build this project uses.", out[i].Version, f)
		}
	}
	return out
}

func (a *Adapter) Assess(ctx context.Context, projects []ecosystem.Project, emit func(project, dep int, assessment ecosystem.Assessment)) {
	ecosystem.EmitAll(a.assessAll(ctx, projects), emit)
}

// assessAll is Assess's answers for every dependency at once: result[i][j]
// describes projects[i].Dependencies[j].
func (a *Adapter) assessAll(ctx context.Context, projects []ecosystem.Project) [][]ecosystem.Assessment {
	out := make([][]ecosystem.Assessment, len(projects))
	type job struct {
		group, artifact string
		repos           []string
		creds           map[string]*credential
		proxy           *proxyConfig
		listing
		err error
		// list is versions as Assess reports them, built on first use and
		// shared by every dependency the job answers; flavoured holds the
		// copies keepFlavour makes, by flavour.
		list      []ecosystem.PublishedVersion
		flavoured map[string][]ecosystem.PublishedVersion
		// java reads the .module files of the versions u considers, for
		// the projects whose Java release guget knows; javaLists holds
		// the lists it marks, by flavour and release.
		java      *javaProbe
		javaLists map[javaListKey][]ecosystem.PublishedVersion
	}
	type use struct {
		i, j int
		job  *job
	}
	jobs := map[string]*job{}
	var uses []use
	for i, project := range projects {
		out[i] = make([]ecosystem.Assessment, len(project.Dependencies))
		for j, dep := range project.Dependencies {
			out[i][j].Advisories = []ecosystem.Advisory{}
			if dep.Source == "" {
				continue // a module or plugin built in this workspace
			}
			// Declarations with no version at all (applied from the build
			// classpath, managed by an outside BOM) are not looked up.
			if dep.EffectiveSpec == "" && dep.Resolved == "" {
				out[i][j].AdvisoryErr = notChecked(dep.Edit.Reason, "no version declared")
				continue
			}
			group, artifact, plugin := artifactOf(dep)
			repos := a.reposFor(dep, project, plugin)
			if len(repos) == 0 {
				// Not a failure: the build gives guget nowhere to look
				// (a module built from another build, or a filter that
				// routes the group away), so the row is left unknown.
				out[i][j].AdvisoryErr = ecosystem.NotChecked + a.noRepository(dep, project, plugin)
				continue
			}
			// Projects asking a repository with different credentials may
			// get different answers, so they do not share a lookup.
			creds := a.credsFor(project)
			proxy := a.proxyFor(project)
			key := group + ":" + artifact
			for _, repo := range repos {
				key += "\x00" + repo + "\x00" + credentialID(a.credIn(creds, repo))
			}
			if proxy != nil {
				key += "\x00proxy=" + proxy.id
			}
			jb := jobs[key]
			if jb == nil {
				jb = &job{group: group, artifact: artifact, repos: repos, creds: creds, proxy: proxy}
				jobs[key] = jb
			}
			uses = append(uses, use{i, j, jb})
		}
	}
	var wg sync.WaitGroup
	for _, jb := range jobs {
		wg.Add(1)
		go func(jb *job) {
			defer wg.Done()
			jb.listing, jb.err = a.lookup(withProxy(ctx, jb.proxy), jb.group, jb.artifact, jb.repos, jb.creds)
		}(jb)
	}
	// The Java release of each project, which a Maven project whose
	// workspace POMs leave it unknown may inherit from a parent in a
	// repository; learned marks those.
	releases := make([]int, len(projects))
	learned := make([]bool, len(projects))
	for i, project := range projects {
		if releases[i] = projectJava(project); releases[i] != 0 {
			continue
		}
		wg.Add(1)
		go func(i int, project ecosystem.Project) {
			defer wg.Done()
			releases[i] = a.remoteJavaRelease(ctx, project)
			learned[i] = releases[i] != 0
		}(i, project)
	}
	wg.Wait()
	// A resolved version whose POM relocates the artifact is deprecated in
	// favour of the new coordinates. The POM comes from the repository that
	// answered, with its credentials.
	type pomKey struct {
		jb      *job
		version string
	}
	var poms []pomKey
	for _, u := range uses {
		dep := projects[u.i].Dependencies[u.j]
		k := pomKey{u.job, dep.Resolved}
		if u.job.err == nil && strings.Contains(dep.Name, ":") && isPlainVersion(dep.Resolved) && slices.Contains(u.job.versions, dep.Resolved) && !slices.Contains(poms, k) {
			poms = append(poms, k)
		}
	}
	relocated := map[pomKey]string{}
	var mu sync.Mutex
	for _, k := range poms {
		wg.Add(1)
		go func(k pomKey) {
			defer wg.Done()
			p, _, err := a.getPOM(withProxy(ctx, k.jb.proxy), []string{k.jb.repoOf(k.version)}, k.jb.creds, k.jb.group, k.jb.artifact, k.version)
			if err != nil {
				return
			}
			if msg := relocation(p); msg != "" {
				mu.Lock()
				relocated[k] = msg
				mu.Unlock()
			}
		}(k)
	}
	wg.Wait()
	// The versions of each list as Assess reports them, before Java is
	// checked: the job's list, with other flavours unlisted.
	flavoured := func(jb *job, dep ecosystem.Dependency) []ecosystem.PublishedVersion {
		if jb.list == nil {
			jb.list = publishedVersions(jb.versions)
			jb.flavoured = map[string][]ecosystem.PublishedVersion{}
			jb.java = newJavaProbe(jb.listing, func(repo string) *credential { return a.credIn(jb.creds, repo) }, jb.group, jb.artifact)
			jb.javaLists = map[javaListKey][]ecosystem.PublishedVersion{}
		}
		current := dep.Resolved
		if current == "" {
			current = Versioning{}.Floor(dep.EffectiveSpec)
		}
		f := flavour(current)
		list, ok := jb.flavoured[f]
		if !ok {
			list = keepFlavour(jb.list, f)
			jb.flavoured[f] = list
		}
		return list
	}
	// Each version u considers is checked against the Java release of
	// the project that declares the dependency.
	for _, u := range uses {
		dep := projects[u.i].Dependencies[u.j]
		release := releases[u.i]
		if u.job.err != nil || release == 0 || !javaChecked(dep) {
			continue
		}
		list := flavoured(u.job, dep)
		wg.Add(1)
		go func(jb *job, list []ecosystem.PublishedVersion, dep ecosystem.Dependency, release int) {
			defer wg.Done()
			jb.java.probe(withProxy(ctx, jb.proxy), a, list, dep, release)
		}(u.job, list, dep, release)
	}
	wg.Wait()
	var audit []advisoryUse
	for _, u := range uses {
		result := &out[u.i][u.j]
		dep := projects[u.i].Dependencies[u.j]
		if u.job.err != nil {
			result.Err = u.job.err.Error()
			result.AdvisoryErr = "vulnerabilities not checked: no repository answered"
			continue
		}
		answered := u.job.repoOf(dep.Resolved)
		if answered != dep.Source {
			result.Source = answered
		}
		result.Unanswered = u.job.unanswered
		a.noteAnswered(dep.Name, answered)
		list := flavoured(u.job, dep)
		if release := releases[u.i]; release != 0 && javaChecked(dep) && len(list) > 0 {
			key := javaListKey{&list[0], release}
			marked, ok := u.job.javaLists[key]
			if !ok {
				marked = u.job.java.withJava(list, release)
				u.job.javaLists[key] = marked
			}
			list = marked
		}
		result.Versions = list
		result.Deprecated = relocated[pomKey{u.job, dep.Resolved}]
		why := a.uncheckedReason(dep, answered)
		switch {
		case why != "":
			result.AdvisoryErr = why
		case !isPlainVersion(dep.Resolved):
			if dep.Resolved == "" && dep.Role != ecosystem.RoleTransitive {
				if v := ecosystem.NewestMatching(Versioning{}, dep.EffectiveSpec, list); isPlainVersion(v) {
					result.AdvisoryVersion = v
					audit = append(audit, advisoryUse{u.i, u.j, dep.Name, v})
					continue
				}
			}
			result.AdvisoryErr = notChecked(dep.Edit.Reason, "no resolved version")
		default:
			audit = append(audit, advisoryUse{u.i, u.j, dep.Name, dep.Resolved})
		}
	}
	a.assessAdvisories(ctx, audit, out)
	for i := range projects {
		if learned[i] {
			for j := range out[i] {
				out[i][j].Platforms = javaPlatform(releases[i])
			}
		}
	}
	return out
}

// uncheckedReason says why dep's name is not sent to OSV, or "" when it may
// be. answered is the repository that has it.
func (a *Adapter) uncheckedReason(dep ecosystem.Dependency, answered string) string {
	switch {
	case !a.public(answered):
		// Coordinates from the project's own repository may be private.
		return ecosystem.NotChecked + "found only in " + repoLabel(answered)
	case !strings.Contains(dep.Name, ":"):
		return ecosystem.NotChecked + "Gradle plugins are not in the advisory database"
	}
	return ""
}

// javaListKey names a version list marked for one Java release: the
// flavoured list it marks, by its first element, and the release.
type javaListKey struct {
	list    *ecosystem.PublishedVersion
	release int
}

// notChecked explains why a dependency's advisories were not checked.
func notChecked(reason, fallback string) string {
	if reason == "" {
		reason = fallback
	}
	return ecosystem.NotChecked + reason
}

// advisoryUse is one dependency to check against OSV.
type advisoryUse struct {
	i, j          int
	name, version string
}

// assessAdvisories asks OSV about the given library versions in one batch.
// A failure is reported in AdvisoryErr, leaving the versions standing.
func (a *Adapter) assessAdvisories(ctx context.Context, uses []advisoryUse, out [][]ecosystem.Assessment) {
	if len(uses) == 0 {
		return
	}
	var queries []osv.Query
	index := map[osv.Query]int{}
	at := make([]int, len(uses))
	for k, u := range uses {
		q := osv.Query{Ecosystem: osv.EcosystemMaven, Name: u.name, Version: u.version}
		n, ok := index[q]
		if !ok {
			n = len(queries)
			index[q] = n
			queries = append(queries, q)
		}
		at[k] = n
	}
	found, err := a.osv.Advisories(ctx, queries, Versioning{}.Compare)
	for k, u := range uses {
		switch {
		case err != nil:
			out[u.i][u.j].AdvisoryErr = err.Error()
		case found[at[k]] != nil:
			out[u.i][u.j].Advisories = found[at[k]]
		}
	}
}
