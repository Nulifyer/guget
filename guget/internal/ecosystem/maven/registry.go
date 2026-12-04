package maven

import (
	"context"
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
	// maxInFlight bounds simultaneous repository requests; Maven Central
	// rate-limits aggressive clients.
	maxInFlight     = 4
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
		return a.fetchMetadata(ctx, req, repo, group, artifact)
	})
	return r.versions, r.found, err
}

type mavenMetadata struct {
	Versions []string `xml:"versioning>versions>version"`
}

// parseMetadata reads the versions a maven-metadata.xml lists. The Plugin
// Portal declares encoding='US-ASCII'; Latin-1 and Windows-1252 are read
// too.
func parseMetadata(data []byte) ([]string, error) {
	text, _, err := toUTF8(data)
	if err != nil {
		return nil, err
	}
	var meta mavenMetadata
	if err := newXMLDecoder(text).Decode(&meta); err != nil {
		return nil, err
	}
	for i, v := range meta.Versions {
		meta.Versions[i] = strings.TrimSpace(v)
	}
	return meta.Versions, nil
}

func (a *Adapter) fetchMetadata(ctx context.Context, req fetch.Request, repo, group, artifact string) (metaResult, error) {
	resp, err := a.fetch.Do(ctx, req)
	switch {
	case fetch.IsNotFound(err):
		return metaResult{}, nil
	case err != nil:
		return metaResult{}, err // the context's error, or "host: reason"
	}
	versions, err := parseMetadata(resp.Body)
	if err != nil {
		return metaResult{}, fmt.Errorf("%s: malformed maven-metadata.xml for %s:%s", repoLabel(repo), group, artifact)
	}
	return metaResult{versions: versions, found: true}, nil
}

// repoLabel names a repository in messages: its host.
func repoLabel(repo string) string { return fetch.Host(repo) }

// lookup asks each repository in turn for group:artifact and returns the
// first listing found and the repository that answered. creds holds the
// credential of each repository that has one.
func (a *Adapter) lookup(ctx context.Context, group, artifact string, repos []string, creds map[string]*credential) ([]string, string, error) {
	var firstErr error
	for _, repo := range repos {
		versions, found, err := a.metadata(ctx, repo, group, artifact, a.credIn(creds, repo))
		if err != nil {
			if ctx.Err() != nil {
				return nil, "", ctx.Err()
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if found {
			return versions, repo, nil
		}
	}
	if firstErr != nil {
		return nil, "", firstErr
	}
	return nil, "", &notFoundError{fmt.Sprintf("%s:%s not found in %s", group, artifact, repoList(repos))}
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

// pickLatest is the newest stable version. A prerelease is offered only
// when current is a prerelease and no stable version is newer than it, or
// when nothing stable is published. When current has a
// flavour, only versions of the same flavour count, unless none has it:
// an Android build of Guava is not updated to the JRE build.
func pickLatest(versions []string, current string) string {
	if f := flavour(current); f != "" {
		var same []string
		for _, v := range versions {
			if flavour(v) == f {
				same = append(same, v)
			}
		}
		if len(same) > 0 {
			versions = same
		}
	}
	best, bestAny := "", ""
	for _, v := range versions {
		if !isPlainVersion(v) {
			continue
		}
		if bestAny == "" || compareVersions(v, bestAny) > 0 {
			bestAny = v
		}
		if isPrerelease(v) {
			continue
		}
		if best == "" || compareVersions(v, best) > 0 {
			best = v
		}
	}
	// From a prerelease, a newer stable release wins over newer
	// prereleases; only when there is none is the newest prerelease offered.
	preCurrent := current != "" && isPrerelease(current)
	if best == "" || (preCurrent && compareVersions(best, current) <= 0) {
		return bestAny
	}
	return best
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
		versions        []string
		answered        string
		err             error
		// list is versions as Assess reports them, built on first use and
		// shared by every dependency the job answers.
		list []ecosystem.PublishedVersion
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
			jb.versions, jb.answered, jb.err = a.lookup(withProxy(ctx, jb.proxy), jb.group, jb.artifact, jb.repos, jb.creds)
		}(jb)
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
			p, _, err := a.getPOM(withProxy(ctx, k.jb.proxy), []string{k.jb.answered}, k.jb.creds, k.jb.group, k.jb.artifact, k.version)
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
	var audit []advisoryUse
	for _, u := range uses {
		result := &out[u.i][u.j]
		dep := projects[u.i].Dependencies[u.j]
		if u.job.err != nil {
			result.Err = u.job.err.Error()
			result.AdvisoryErr = "vulnerabilities not checked: no repository answered"
			continue
		}
		if u.job.answered != dep.Source {
			result.Source = u.job.answered
		}
		a.noteAnswered(dep.Name, u.job.answered)
		current := dep.Resolved
		if current == "" {
			current = Versioning{}.Floor(dep.EffectiveSpec)
		}
		result.Latest = pickLatest(u.job.versions, current)
		if u.job.list == nil {
			u.job.list = publishedVersions(u.job.versions)
		}
		result.Versions = u.job.list
		result.Deprecated = relocated[pomKey{u.job, dep.Resolved}]
		switch {
		case !a.public(u.job.answered):
			// Coordinates from the project's own repository may be private.
			result.AdvisoryErr = ecosystem.NotChecked + "found only in " + repoLabel(u.job.answered)
		case !strings.Contains(dep.Name, ":"):
			result.AdvisoryErr = ecosystem.NotChecked + "Gradle plugins are not in the advisory database"
		case !isPlainVersion(dep.Resolved):
			result.AdvisoryErr = notChecked(dep.Edit.Reason, "no resolved version")
		default:
			audit = append(audit, advisoryUse{u.i, u.j, dep.Name, dep.Resolved})
		}
	}
	a.assessAdvisories(ctx, audit, out)
	return out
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
