package gomod

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	pathpkg "path"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// guget looks up a module that GOPROXY sends to "direct", or that GONOPROXY
// keeps from every proxy, in the module's own repository, as the go command
// does (cmd/go/internal/vcs.RepoRootForImportPath, then
// cmd/go/internal/modfetch's codeRepo): it finds the repository from the
// host's go-get page, lists the repository's tags over git's smart HTTP
// protocol, and reads go.mod files at the tags it needs. It never runs the
// go command or git; the only program it may run is a credential helper.

// DirectEnv opts in, when set to 1, to looking modules up in their own
// repositories: those GOPRIVATE or GONOPROXY names, and those GOPROXY sends
// to direct. The name dates from when guget asked `go list` for them.
const DirectEnv = "GUGET_GO_LIST"

func (a *Adapter) directEnabled() bool {
	return a.direct || a.env.lookup(DirectEnv) == "1"
}

// needsDirect reports whether err, from looking path up through the
// proxies, leaves a module the go command would fetch from its repository,
// and the user asked guget to look such modules up.
func (a *Adapter) needsDirect(r route, err error) bool {
	if !a.directEnabled() || !r.direct {
		return false
	}
	return len(r.proxies) == 0 || errors.Is(err, errDirect)
}

// sourceOf is the Source to report for what proxy answered, or, when proxy
// is "", the repository info came from.
func sourceOf(proxy string, info *moduleInfo) string {
	if proxy == "" {
		return info.from
	}
	return redact(proxy)
}

// directModule looks path up in its repository, once however many callers
// ask. A result is reused for cacheTTL; a failure is not kept.
func (a *Adapter) directModule(ctx context.Context, path string) (*moduleInfo, error) {
	return a.client.modules.Get(ctx, "direct "+path, func(ctx context.Context, _ **moduleInfo) (*moduleInfo, error) {
		return a.client.lookupDirect(ctx, path)
	})
}

// repoRoot is where a module's code is, as cmd/go/internal/vcs.RepoRoot.
type repoRoot struct {
	vcs    string // git, mod (a module proxy), or another system cmd/go knows
	repo   string // the repository's (or module proxy's) URL
	root   string // the import path the repository holds
	subdir string // the directory in the repository that holds root
}

var vcsNames = map[string]string{"git": "Git", "hg": "Mercurial", "svn": "Subversion", "bzr": "Bazaar", "fossil": "Fossil"}

func notGit(path, vcs string) error {
	name := vcsNames[vcs]
	if name == "" {
		name = vcs
	}
	return fmt.Errorf("%s is in a %s (%s) repository; guget reads git repositories only, so set GOPROXY to a module proxy that serves it", path, name, vcs)
}

// staticRepos are the hosts the go command knows without asking them
// (cmd/go/internal/vcs.vcsPaths), with the repository URL each match gives.
var staticRepos = []struct {
	prefix      string
	re          *regexp.Regexp
	vcs         string
	noVCSSuffix bool
}{
	{"github.com", regexp.MustCompile(`^(?P<root>github\.com/[\w.\-]+/[\w.\-]+)(/[\w.\-]+)*$`), "git", true},
	{"bitbucket.org", regexp.MustCompile(`^(?P<root>bitbucket\.org/[\w.\-]+/[\w.\-]+)(/[\w.\-]+)*$`), "git", true},
	{"hub.jazz.net/git", regexp.MustCompile(`^(?P<root>hub\.jazz\.net/git/[a-z0-9]+/[\w.\-]+)(/[\w.\-]+)*$`), "git", true},
	{"git.apache.org", regexp.MustCompile(`^(?P<root>git\.apache\.org/[a-z0-9_.\-]+\.git)(/[\w.\-]+)*$`), "git", false},
	{"git.openstack.org", regexp.MustCompile(`^(?P<root>git\.openstack\.org/[\w.\-]+/[\w.\-]+)(\.git)?(/[\w.\-]+)*$`), "git", false},
	{"chiselapp.com", regexp.MustCompile(`^(?P<root>chiselapp\.com/user/[A-Za-z0-9]+/repository/[\w.\-]+)$`), "fossil", false},
}

// anyRepo is the go command's pattern for a path that names its version
// control system: host/path.vcs/more. The repository URL leaves .vcs off.
var anyRepo = regexp.MustCompile(`^(?P<root>(?P<repo>([a-z0-9.\-]+\.)+[a-z0-9.\-]+(:[0-9]+)?(/~?[\w.\-]+)+?)\.(?P<vcs>bzr|fossil|git|hg|svn))(/~?[\w.\-]+)*$`)

// launchpad is tried after the go-get page, as the go command does.
var launchpad = regexp.MustCompile(`^launchpad\.net/((?P<project>[A-Za-z0-9_.\-]+)(?P<series>/[A-Za-z0-9_.\-]+)?|~[A-Za-z0-9_.\-]+/(\+junk|[A-Za-z0-9_.\-]+)/[A-Za-z0-9_.\-]+)(/[A-Za-z0-9_.\-]+)*$`)

func hasPathPrefix(s, prefix string) bool {
	return s == prefix || strings.HasPrefix(s, prefix+"/")
}

// staticRepoRoot finds path's repository without the network, when its host
// is one the go command knows or the path names its version control
// system. ok is false when the host's go-get page must say.
func staticRepoRoot(path string) (rr repoRoot, ok bool, err error) {
	for _, s := range staticRepos {
		if !hasPathPrefix(path, s.prefix) {
			continue
		}
		m := s.re.FindStringSubmatch(path)
		if m == nil {
			return repoRoot{}, false, fmt.Errorf("invalid %s import path %q", s.prefix, path)
		}
		root := m[s.re.SubexpIndex("root")]
		if s.noVCSSuffix {
			for vcs := range vcsNames {
				if strings.HasSuffix(root, "."+vcs) {
					return repoRoot{}, false, fmt.Errorf("invalid version control suffix in %s path", s.prefix)
				}
			}
		}
		if s.vcs != "git" {
			return repoRoot{}, false, notGit(path, s.vcs)
		}
		return repoRoot{vcs: s.vcs, repo: "https://" + root, root: root}, true, nil
	}
	if m := anyRepo.FindStringSubmatch(path); m != nil {
		vcs := m[anyRepo.SubexpIndex("vcs")]
		if vcs != "git" {
			return repoRoot{}, false, notGit(path, vcs)
		}
		return repoRoot{vcs: vcs, repo: "https://" + m[anyRepo.SubexpIndex("repo")], root: m[anyRepo.SubexpIndex("root")]}, true, nil
	}
	return repoRoot{}, false, nil
}

// goImport is one go-import meta tag: "prefix vcs repo [subdir]".
type goImport struct {
	prefix, vcs, repo, subdir string
}

// parseGoImports reads the go-import meta tags in a go-get page's head, as
// cmd/go/internal/vcs.parseMetaGoImports does in module mode: "mod"
// entries first, and an entry of another system dropped when a "mod" entry
// has its prefix.
func parseGoImports(page []byte) ([]goImport, error) {
	d := xml.NewDecoder(bytes.NewReader(page))
	d.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		switch strings.ToLower(charset) {
		case "utf-8", "ascii":
			return input, nil
		}
		return nil, fmt.Errorf("cannot decode a go-get page in %q", charset)
	}
	d.Strict = false
	attr := func(attrs []xml.Attr, name string) string {
		for _, a := range attrs {
			if strings.EqualFold(a.Name.Local, name) {
				return a.Value
			}
		}
		return ""
	}
	var all []goImport
	for {
		t, err := d.RawToken()
		if err != nil {
			if errors.Is(err, io.EOF) || len(all) > 0 {
				break
			}
			return nil, err
		}
		if e, ok := t.(xml.StartElement); ok && strings.EqualFold(e.Name.Local, "body") {
			break
		}
		if e, ok := t.(xml.EndElement); ok && strings.EqualFold(e.Name.Local, "head") {
			break
		}
		e, ok := t.(xml.StartElement)
		if !ok || !strings.EqualFold(e.Name.Local, "meta") || attr(e.Attr, "name") != "go-import" {
			continue
		}
		if f := strings.Fields(attr(e.Attr, "content")); len(f) == 3 || len(f) == 4 {
			gi := goImport{prefix: f[0], vcs: f[1], repo: f[2]}
			if len(f) == 4 {
				gi.subdir = f[3]
			}
			all = append(all, gi)
		}
	}
	var out []goImport
	mod := map[string]bool{}
	for _, gi := range all {
		if gi.vcs == "mod" {
			mod[gi.prefix] = true
			out = append(out, gi)
		}
	}
	for _, gi := range all {
		if gi.vcs != "mod" && !mod[gi.prefix] {
			out = append(out, gi)
		}
	}
	return out, nil
}

// matchGoImport picks the tag whose prefix holds path
// (cmd/go/internal/vcs.matchGoImport): one tag, or a "mod" tag before
// others.
func matchGoImport(imports []goImport, path string) (goImport, error) {
	match := -1
	for i, gi := range imports {
		if !hasPathPrefix(path, gi.prefix) {
			continue
		}
		if match >= 0 {
			if imports[match].vcs == "mod" && gi.vcs != "mod" {
				break
			}
			return goImport{}, fmt.Errorf("several go-import meta tags match %s", path)
		}
		match = i
	}
	if match < 0 {
		return goImport{}, errNotFound
	}
	return imports[match], nil
}

// goImports reads the go-import tags of path's go-get page.
func (c *proxyClient) goImports(ctx context.Context, path string) ([]goImport, string, error) {
	page := "https://" + path + "?go-get=1"
	body, err := c.get(ctx, page)
	if errors.Is(err, errNotFound) {
		return nil, page, fmt.Errorf("no go-import meta tag at %s", page)
	}
	if err != nil {
		if fetch.IsContext(err) {
			return nil, page, err
		}
		return nil, page, fmt.Errorf("cannot read %s: %w", page, err)
	}
	imports, err := parseGoImports(body)
	if err != nil {
		return nil, page, fmt.Errorf("%s: %w", page, err)
	}
	return imports, page, nil
}

// repoRootFor finds path's repository as RepoRootForImportPath does: a host
// the go command knows, a path naming its version control system, then the
// go-get page, whose go-import tag the page of its prefix must repeat.
func (c *proxyClient) repoRootFor(ctx context.Context, path string) (repoRoot, error) {
	if rr, ok, err := staticRepoRoot(path); ok || err != nil {
		return rr, err
	}
	imports, page, err := c.goImports(ctx, path)
	var gi goImport
	if err == nil {
		gi, err = matchGoImport(imports, path)
		if errors.Is(err, errNotFound) {
			err = fmt.Errorf("no go-import meta tag at %s", page)
		}
	}
	if err != nil {
		if launchpad.MatchString(path) {
			return repoRoot{}, notGit(path, "bzr")
		}
		return repoRoot{}, err
	}
	if gi.prefix != path {
		again, _, err := c.goImports(ctx, gi.prefix)
		if err != nil && fetch.IsContext(err) {
			return repoRoot{}, err
		}
		if confirm, merr := matchGoImport(again, path); err != nil || merr != nil || confirm != gi {
			return repoRoot{}, fmt.Errorf("the go-get page of %s does not confirm its go-import meta tag in %s", gi.prefix, page)
		}
	}
	u, err := url.Parse(gi.repo)
	if err != nil || u.Host == "" {
		return repoRoot{}, fmt.Errorf("%s names an invalid repository URL %q", page, gi.repo)
	}
	if u.Scheme != "https" {
		return repoRoot{}, fmt.Errorf("%s names repository %s; guget fetches repositories over https only", page, redact(gi.repo))
	}
	return repoRoot{vcs: gi.vcs, repo: strings.TrimSuffix(gi.repo, "/"), root: gi.prefix, subdir: gi.subdir}, nil
}

// govcsAllows follows GOVCS (cmd/go/internal/vcs.CheckGOVCS): the first
// rule whose pattern matches root decides, "public" and "private" matching
// by GOPRIVATE, and the go command's default rules,
// private:all,public:git|hg, come last.
func (e *goEnv) govcsAllows(root, vcs string) error {
	private := module.MatchPrefixPatterns(e.get("GOPRIVATE"), root)
	rules := "private:all,public:git|hg"
	if s := strings.TrimSpace(e.get("GOVCS")); s != "" {
		rules = s + "," + rules
	}
	for _, item := range strings.Split(rules, ",") {
		pattern, list, ok := strings.Cut(strings.TrimSpace(item), ":")
		pattern, list = strings.TrimSpace(pattern), strings.TrimSpace(list)
		if !ok || pattern == "" || list == "" {
			return fmt.Errorf("invalid GOVCS entry %q", strings.TrimSpace(item))
		}
		var match bool
		switch pattern {
		case "private":
			match = private
		case "public":
			match = !private
		default:
			match = module.MatchPrefixPatterns(pattern, root)
		}
		if !match {
			continue
		}
		for _, allowed := range strings.Split(list, "|") {
			if a := strings.TrimSpace(allowed); a == vcs || a == "all" {
				return nil
			}
		}
		break
	}
	what := "public"
	if private {
		what = "private"
	}
	return fmt.Errorf("GOVCS disallows using %s for %s %s; see 'go help vcs'", vcs, what, root)
}

// lookupDirect looks path up in its repository.
func (c *proxyClient) lookupDirect(ctx context.Context, path string) (*moduleInfo, error) {
	if err := module.CheckPath(path); err != nil {
		return nil, err
	}
	rr, err := c.repoRootFor(ctx, path)
	if err != nil {
		return nil, err
	}
	if rr.vcs == "mod" {
		info, err := c.fetchModule(ctx, rr.repo, path)
		if err != nil {
			return nil, err
		}
		out := *info
		out.from = redact(rr.repo)
		return &out, nil
	}
	if err := c.env.govcsAllows(rr.root, rr.vcs); err != nil {
		return nil, err
	}
	if rr.vcs != "git" {
		return nil, notGit(path, rr.vcs)
	}
	m, err := newDirectRepo(c, rr, path)
	if err != nil {
		return nil, err
	}
	info, err := m.lookup(ctx)
	if err != nil {
		if fetch.IsContext(err) {
			return nil, err
		}
		var fe *fetch.Error
		if errors.As(err, &fe) || errors.Is(err, errNotFound) {
			return nil, err
		}
		return nil, fmt.Errorf("%s: %w", redact(rr.repo), err)
	}
	return info, nil
}

// directRepo is one module in a git repository, as modfetch's codeRepo.
type directRepo struct {
	git *gitRepo
	// modPath is the module path; root the import path of the repository's
	// root; codeDir the module's directory in the repository; pathMajor
	// the module path's major suffix (/v2, .v1, or "").
	modPath, root, codeDir, pathMajor string

	tags   map[string]string // tag name to commit
	head   string
	goMods map[string]bool // whether a version's tag has a go.mod
}

func newDirectRepo(c *proxyClient, rr repoRoot, path string) (*directRepo, error) {
	pathPrefix, pathMajor, ok := module.SplitPathVersion(path)
	if !ok {
		return nil, fmt.Errorf("invalid module path %s", path)
	}
	if rr.root == path {
		pathPrefix = path
	}
	codeDir := ""
	if rr.root != path {
		if !hasPathPrefix(pathPrefix, rr.root) {
			return nil, fmt.Errorf("the repository of %s cannot hold module %s", rr.root, path)
		}
		codeDir = strings.Trim(pathPrefix[len(rr.root):], "/")
	}
	if rr.subdir != "" {
		codeDir = pathpkg.Join(rr.subdir, codeDir)
	}
	return &directRepo{git: &gitRepo{c: c, url: rr.repo}, modPath: path, root: rr.root, codeDir: codeDir, pathMajor: pathMajor,
		tags: map[string]string{}, goMods: map[string]bool{}}, nil
}

// tagOf is the tag that names version v of the module.
func (m *directRepo) tagOf(v string) string {
	v = strings.TrimSuffix(v, "+incompatible")
	if m.codeDir != "" {
		return m.codeDir + "/" + v
	}
	return v
}

func (m *directRepo) lookup(ctx context.Context) (*moduleInfo, error) {
	if err := m.git.discover(ctx); err != nil {
		return nil, err
	}
	prefix := "refs/tags/"
	if m.codeDir != "" {
		prefix += m.codeDir + "/"
	}
	refs, err := m.git.listRefs(ctx, prefix)
	if err != nil {
		return nil, err
	}
	for _, r := range refs {
		if r.name == "HEAD" {
			m.head = r.hash
		} else if tag, ok := strings.CutPrefix(r.name, "refs/tags/"); ok {
			m.tags[tag] = r.hash
		}
	}
	versions, err := m.versions(ctx)
	if err != nil {
		return nil, err
	}
	info := &moduleInfo{versions: versions, from: redact(m.git.url)}
	latest, commit := latestVersion(versions), ""
	if latest != "" {
		commit = m.tags[m.tagOf(latest)]
	} else {
		// No version: @latest is the default branch's pseudo-version.
		if m.head == "" {
			return nil, fmt.Errorf("%w in %s: no version tags and no default branch", errNotFound, redact(m.git.url))
		}
		when, err := m.git.commitTime(ctx, m.head)
		if err != nil {
			return nil, err
		}
		latest, commit = module.PseudoVersion(module.PathMajorPrefix(m.pathMajor), "", when, m.head[:12]), m.head
		info.versions = []string{latest}
	}
	if data, err := m.goMod(ctx, commit); err != nil {
		return nil, err
	} else if data != nil {
		if f, err := modfile.ParseLax(m.modPath+"@"+latest+"/go.mod", data, nil); err == nil {
			if f.Module != nil {
				info.deprecated = f.Module.Deprecated
			}
			info.retracts = f.Retract
		}
	}
	// legacyLatest: @latest prefers +incompatible versions when the newest
	// compatible version that is not retracted has no go.mod.
	compatible, incompatible := "", false
	for _, v := range info.versions {
		switch {
		case semver.Build(v) == "+incompatible":
			incompatible = true
		case retracted(v, info) == nil && !module.IsPseudoVersion(v):
			compatible = v
		}
	}
	if incompatible && compatible != "" {
		has, err := m.hasGoMod(ctx, compatible)
		info.legacy = err == nil && !has
	}
	return info, nil
}

// versions lists the module's versions from its tags, as codeRepo.Versions
// and appendIncompatibleVersions do.
func (m *directRepo) versions(ctx context.Context) ([]string, error) {
	// gopkg.in/x.v2-unstable has no tags of its own (those are x.v2's).
	if strings.HasPrefix(m.modPath, "gopkg.in/") && strings.HasSuffix(m.modPath, "-unstable") {
		return nil, nil
	}
	names := make([]string, 0, len(m.tags))
	for name := range m.tags {
		names = append(names, name)
	}
	sort.Strings(names)
	var list, incompatible []string
	for _, name := range names {
		v := name
		if m.codeDir != "" {
			var ok bool
			if v, ok = strings.CutPrefix(name, m.codeDir+"/"); !ok {
				continue
			}
		}
		if v == "" || v != semver.Canonical(v) || module.IsPseudoVersion(v) {
			continue
		}
		if module.CheckPathMajor(v, m.pathMajor) != nil {
			if m.codeDir == "" && m.pathMajor == "" && semver.Major(v) > "v1" {
				incompatible = append(incompatible, v)
			}
			continue
		}
		list = append(list, v)
	}
	semver.Sort(list)
	semver.Sort(incompatible)
	if len(incompatible) == 0 || m.pathMajor != "" {
		return list, nil
	}
	if len(list) > 0 {
		// A go.mod in the newest compatible version: the author means
		// users to stay on v0 or v1 (golang.org/issue/34189).
		has, err := m.hasGoMod(ctx, list[len(list)-1])
		if err != nil {
			return nil, err
		}
		if has {
			return list, nil
		}
	}
	// The newest version of each major decides for the major, so that no
	// major is offered in part: all checked in one go.
	var newest []string
	for i, v := range incompatible {
		if i == len(incompatible)-1 || semver.Major(incompatible[i+1]) != semver.Major(v) {
			newest = append(newest, v)
		}
	}
	if err := m.checkGoMods(ctx, newest); err != nil {
		return nil, err
	}
	hasGoMod := map[string]bool{}
	for _, v := range newest {
		hasGoMod[semver.Major(v)] = m.goMods[v]
	}
	for _, v := range incompatible {
		if !hasGoMod[semver.Major(v)] {
			list = append(list, v+"+incompatible")
		}
	}
	return list, nil
}

// hasGoMod reports whether the tag of version v has a go.mod at the
// repository's root (only a module at the root has +incompatible
// versions).
func (m *directRepo) hasGoMod(ctx context.Context, v string) (bool, error) {
	if err := m.checkGoMods(ctx, []string{v}); err != nil {
		return false, err
	}
	return m.goMods[v], nil
}

// checkGoMods records in goMods whether each version's tag has a go.mod at
// the repository's root, asking about all of them at once.
func (m *directRepo) checkGoMods(ctx context.Context, versions []string) error {
	byCommit := map[string][]string{}
	var commits []string
	for _, v := range versions {
		if _, ok := m.goMods[v]; ok {
			continue
		}
		commit, ok := m.tags[m.tagOf(v)]
		if !ok {
			return fmt.Errorf("no tag %s", m.tagOf(v))
		}
		if byCommit[commit] == nil {
			commits = append(commits, commit)
		}
		byCommit[commit] = append(byCommit[commit], v)
	}
	if len(commits) == 0 {
		return nil
	}
	found, err := m.git.lookPaths(ctx, commits, []string{"go.mod"})
	if err != nil {
		return err
	}
	for commit, vs := range byCommit {
		_, has := found[commit]["go.mod"]
		for _, v := range vs {
			m.goMods[v] = has
		}
	}
	return nil
}

// goMod reads the module's go.mod at commit, from codeDir/vN/go.mod for a
// major version kept in a subdirectory, as codeRepo.findDir does, else
// codeDir/go.mod. A commit without one gives nil.
func (m *directRepo) goMod(ctx context.Context, commit string) ([]byte, error) {
	var paths []string
	if m.pathMajor != "" && m.root != m.modPath && !strings.HasPrefix(m.pathMajor, ".") {
		paths = append(paths, pathpkg.Join(m.codeDir, m.pathMajor[1:], "go.mod"))
	}
	file := pathpkg.Join(m.codeDir, "go.mod")
	paths = append(paths, file)
	files, err := m.git.readFiles(ctx, commit, paths...)
	if err != nil {
		return nil, err
	}
	if len(paths) == 2 {
		if data := files[paths[0]]; data != nil && isMajor(modfile.ModulePath(data), m.pathMajor) {
			return data, nil
		}
	}
	return files[file], nil
}

// isMajor reports whether module path mpath has major suffix pathMajor.
func isMajor(mpath, pathMajor string) bool {
	if mpath == "" {
		return false
	}
	_, mpathMajor, ok := module.SplitPathVersion(mpath)
	if !ok {
		return false
	}
	if pathMajor == "" || mpathMajor == "" {
		return pathMajor == mpathMajor
	}
	return pathMajor[1:] == mpathMajor[1:]
}

// gitDo sends req to the repository at repo with GOAUTH's credentials.
// After a 4xx it runs GOAUTH's URL-specific pass, as get does; after a 401
// or 403 with nothing new from GOAUTH, it asks `git credential fill`, as git
// itself would when the go command runs it.
func (c *proxyClient) gitDo(ctx context.Context, repo string, req fetch.Request) ([]byte, error) {
	send := func(h http.Header) (*fetch.Response, error) {
		r := req
		r.Header = req.Header.Clone()
		withHeaders(&r, h)
		return c.fetch.Do(ctx, r)
	}
	sent, err := c.auth.headers(ctx, req.URL)
	if err != nil {
		return nil, err
	}
	resp, err := send(sent)
	var fe *fetch.Error
	if errors.As(err, &fe) && fe.StatusCode >= 400 && fe.StatusCode < 500 {
		h, ok := c.auth.retry(ctx, req.URL, fe.StatusCode, fe.Reason, sent)
		if !ok && (fe.StatusCode == http.StatusUnauthorized || fe.StatusCode == http.StatusForbidden) {
			h, ok = c.gitHelper(ctx, repo, sent)
		}
		if ok {
			resp, err = send(h)
		}
	}
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// gitHelper asks `git credential fill` for repo's credentials, once per
// repository, in the user's home directory: never in a project, whose own
// git configuration could name a helper. GOAUTH=off turns it off.
func (c *proxyClient) gitHelper(ctx context.Context, repo string, sent http.Header) (http.Header, bool) {
	if !applies(repo) || strings.TrimSpace(c.env.get("GOAUTH")) == "off" {
		return nil, false
	}
	home := c.env.lookup("HOME")
	if runtime.GOOS == "windows" {
		home = c.env.lookup("USERPROFILE")
	}
	if home == "" {
		return nil, false
	}
	g := c.auth
	g.mu.Lock()
	defer g.mu.Unlock()
	if h := g.load(repo); h != nil && !reflect.DeepEqual(h, sent) {
		return h, true
	}
	key := "git credential " + repo
	if g.asked[key] {
		return nil, false
	}
	g.asked[key] = true
	prefix, h, err := g.gitCredential(ctx, home, repo)
	if err != nil {
		return nil, false
	}
	g.store(prefix, h)
	return h, true
}
