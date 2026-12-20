package gomod

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

const (
	// cacheTTL is how long a proxy answer is reused across reloads.
	cacheTTL = 15 * time.Minute
	// maxConcurrentFetches bounds modules fetched at once.
	maxConcurrentFetches = 8
	// maxSuccessorProbes bounds how many majors past the current one guget
	// looks for.
	maxSuccessorProbes = 8
	// successorTimeout bounds a successor probe running in the background.
	successorTimeout = time.Minute
	maxBody          = 8 << 20
)

// errNotFound is a proxy's 404 or 410: it has no such module or version.
var errNotFound = errors.New("not found")

// moduleInfo is what a proxy says about one module path.
type moduleInfo struct {
	// versions are the tagged versions from @v/list, or the @latest version
	// when the list has none.
	versions   []string
	deprecated string
	retracts   []*modfile.Retract
	// legacy is legacyLatest's answer for a module looked up in its
	// repository: @latest is a +incompatible version although the module
	// has compatible ones.
	legacy bool
	// from is the repository's URL for a module looked up there.
	from string
}

type proxyClient struct {
	fetch *fetch.Client
	env   *goEnv
	auth  *goAuth

	// modules holds what each proxy says about each module path; latest
	// holds @latest probes. Both are keyed by fetch.Key of the module's
	// base URL, so a proxy's credentials are never part of a key.
	modules *fetch.Cache[*moduleInfo]
	latest  *fetch.Cache[*moduleInfo]
	// files holds a version's .info and .mod documents, which never change
	// once published, keyed by fetch.Key of their URL.
	files *fetch.Cache[[]byte]
	// successors holds each module's successor probe ("path/vN version",
	// or ""), keyed like modules.
	successors *fetch.Cache[string]
	// probes bounds the successor probes that fetch at once.
	probes chan struct{}
	// found holds what each running successor probe has found so far,
	// keyed like successors: a newer major it found before it asks
	// whether there is one newer still.
	foundMu sync.Mutex
	found   map[string]*foundSoFar
	// pkgsite holds pkg.go.dev's answers, keyed by request URL.
	pkgsite    *fetch.Cache[[]byte]
	pkgsiteURL string
}

func newProxyClient(doer ecosystem.HTTPDoer, env *goEnv, run authExec, pkgsite string) *proxyClient {
	if pkgsite == "" {
		pkgsite = PkgSite
	}
	return &proxyClient{fetch: fetch.New(fetch.Options{HTTP: doer, MaxBody: maxBody}), env: env, auth: newGoAuth(env, run),
		modules: fetch.NewCache[*moduleInfo](cacheTTL), latest: fetch.NewCache[*moduleInfo](cacheTTL),
		files: fetch.NewCache[[]byte](cacheTTL), successors: fetch.NewCache[string](cacheTTL),
		probes:     make(chan struct{}, maxConcurrentFetches),
		pkgsite:    fetch.NewCache[[]byte](cacheTTL),
		pkgsiteURL: strings.TrimRight(pkgsite, "/")}
}

// moduleKey is the cache key for path on proxy.
func moduleKey(proxy, path string) string {
	return fetch.Key(fetch.Request{URL: proxy + "/" + path})
}

// module fetches the versions, deprecation, retractions, and successor of
// path from proxy, once however many callers ask. A result is reused for
// cacheTTL; a failure is not kept.
func (c *proxyClient) module(ctx context.Context, proxy, path string) (*moduleInfo, error) {
	return c.modules.Get(ctx, moduleKey(proxy, path), func(ctx context.Context, _ **moduleInfo) (*moduleInfo, error) {
		return c.fetchModule(ctx, proxy, path)
	})
}

func (c *proxyClient) fetchModule(ctx context.Context, proxy, path string) (*moduleInfo, error) {
	escaped, err := module.EscapePath(path)
	if err != nil {
		return nil, fmt.Errorf("invalid module path: %w", err)
	}
	body, err := c.get(ctx, proxy+"/"+escaped+"/@v/list")
	if err != nil {
		return nil, describe(proxy, err)
	}
	info := &moduleInfo{}
	scanner := bufio.NewScanner(bytes.NewReader(body))
	for scanner.Scan() {
		// As in the go command, a list line may carry a timestamp after the
		// version, and pseudo-versions in it are ignored: they are not
		// releases, and @latest names one when there is nothing else.
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 {
			continue
		}
		v := fields[0]
		if semver.IsValid(v) && !module.IsPseudoVersion(v) && module.CheckPathMajor(v, pathMajor(path)) == nil {
			info.versions = append(info.versions, v)
		}
	}
	semver.Sort(info.versions)
	latest := latestVersion(info.versions)
	if latest == "" {
		v, err := c.latestOf(ctx, proxy, path)
		if err != nil {
			return nil, describe(proxy, err)
		}
		if v != "" && !contains(info.versions, v) {
			info.versions = append(info.versions, v)
			semver.Sort(info.versions)
		}
		latest = v
	}
	if latest == "" {
		// An empty list and no @latest: the go command's query finds no
		// version here, which it treats like a 404 and tries the next proxy.
		return nil, describe(proxy, errNotFound)
	}
	// For a caller that runs Followups, the successor probe runs while the
	// rest of the assessment does. proxy.golang.org answers a path it has
	// looked up before in tens of milliseconds, but its first lookup of a
	// path that does not exist (golang.org/x/net/v3) asks the origin and can
	// take half a minute. The CLI shows no successor, so it does not ask.
	if ecosystem.FollowsUp(ctx) {
		c.startSuccessor(ctx, proxy, path, info.versions)
	}
	if err := c.readModFile(ctx, proxy, path, latest, info); err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return info, nil
}

// latestVersion is the version whose go.mod declares the module's
// deprecation and retractions, as the go command picks it: the highest
// release, preferring versions with a go.mod over +incompatible ones, then
// the highest prerelease. Retractions are not considered here.
func latestVersion(versions []string) string {
	var release, incompatible, pre string
	for _, v := range versions {
		switch {
		case semver.Prerelease(v) != "":
			if pre == "" || semver.Compare(v, pre) > 0 {
				pre = v
			}
		case semver.Build(v) == "+incompatible":
			if incompatible == "" || semver.Compare(v, incompatible) > 0 {
				incompatible = v
			}
		default:
			if release == "" || semver.Compare(v, release) > 0 {
				release = v
			}
		}
	}
	for _, v := range []string{release, incompatible, pre} {
		if v != "" {
			return v
		}
	}
	return ""
}

// readModFile reads the deprecation and retractions from version's go.mod.
// A missing or unreadable go.mod leaves them empty.
func (c *proxyClient) readModFile(ctx context.Context, proxy, path, version string, info *moduleInfo) error {
	body, err := c.versionFile(ctx, proxy, path, version, "mod")
	if err != nil {
		return err
	}
	f, err := modfile.ParseLax(path+"@"+version+"/go.mod", body, nil)
	if err != nil {
		return err
	}
	if f.Module != nil {
		info.deprecated = f.Module.Deprecated
	}
	info.retracts = f.Retract
	return nil
}

// latestOf asks proxy for path's @latest version. A module the proxy does not
// know gives "" and no error.
func (c *proxyClient) latestOf(ctx context.Context, proxy, path string) (string, error) {
	info, err := c.latest.Get(ctx, moduleKey(proxy, path), func(ctx context.Context, _ **moduleInfo) (*moduleInfo, error) {
		escaped, err := module.EscapePath(path)
		if err != nil {
			return &moduleInfo{}, nil
		}
		body, err := c.get(ctx, proxy+"/"+escaped+"/@latest")
		if errors.Is(err, errNotFound) {
			return &moduleInfo{}, nil
		}
		if err != nil {
			return nil, err
		}
		var doc struct{ Version string }
		if err := json.Unmarshal(body, &doc); err != nil {
			return nil, fmt.Errorf("@latest: %w", err)
		}
		if !semver.IsValid(doc.Version) {
			return &moduleInfo{}, nil
		}
		return &moduleInfo{versions: []string{doc.Version}}, nil
	})
	if err != nil || len(info.versions) == 0 {
		return "", err
	}
	return info.versions[0], nil
}

// startSuccessor starts the successor probe of path on proxy, unless one
// has run or is running, and returns a channel that gets its answer. The
// probe outlives ctx's cancellation, up to successorTimeout, so that its
// answer is kept for the next assessment.
func (c *proxyClient) startSuccessor(ctx context.Context, proxy, path string, versions []string) <-chan string {
	done := make(chan string, 1)
	key := moduleKey(proxy, path)
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), successorTimeout)
		defer cancel()
		s, _ := c.successors.Get(ctx, key, func(ctx context.Context, _ *string) (string, error) {
			select {
			case c.probes <- struct{}{}:
			case <-ctx.Done():
				return "", ctx.Err()
			}
			defer func() { <-c.probes }()
			defer c.foundDone(key)
			return c.successor(ctx, proxy, path, versions, func(s string) { c.foundOne(key, s) })
		})
		done <- s
	}()
	return done
}

// successorKnown is the successor probe's answer for path on proxy when it
// has one already, without waiting: Followups delivers the rest. Without
// the Followups mark on ctx it is always "", and nothing is asked.
func (c *proxyClient) successorKnown(ctx context.Context, proxy, path string, versions []string) string {
	if !ecosystem.FollowsUp(ctx) {
		return ""
	}
	select {
	case s := <-c.startSuccessor(ctx, proxy, path, versions):
		return s
	default:
	}
	s, _ := c.successors.Peek(moduleKey(proxy, path))
	return s
}

// foundSoFar is what a running successor probe has found: value, and a
// channel closed when it finds more or ends.
type foundSoFar struct {
	value   string
	changed chan struct{}
}

// foundOne records that the probe of key found s.
func (c *proxyClient) foundOne(key, s string) {
	c.foundMu.Lock()
	defer c.foundMu.Unlock()
	if c.found == nil {
		c.found = map[string]*foundSoFar{}
	}
	old := c.found[key]
	c.found[key] = &foundSoFar{value: s, changed: make(chan struct{})}
	if old != nil {
		close(old.changed)
	}
}

// foundDone forgets the probe of key, which has ended.
func (c *proxyClient) foundDone(key string) {
	c.foundMu.Lock()
	defer c.foundMu.Unlock()
	if old := c.found[key]; old != nil {
		close(old.changed)
		delete(c.found, key)
	}
}

// foundSoFar is what the running probe of key has found, and a channel
// closed when that changes; nil when no probe of key runs or it has found
// nothing yet.
func (c *proxyClient) foundSoFar(key string) (string, <-chan struct{}) {
	c.foundMu.Lock()
	defer c.foundMu.Unlock()
	if f := c.found[key]; f != nil {
		return f.value, f.changed
	}
	return "", nil
}

// successor looks for the module's next major versions, which live at other
// paths (/v2, /v3; .v2 for gopkg.in), and names the newest one found,
// telling found about each one as it finds it. A probe that fails, rather
// than finding no such module, is an error, so that its answer is not
// kept.
func (c *proxyClient) successor(ctx context.Context, proxy, path string, versions []string, found func(string)) (string, error) {
	prefix, major, ok := module.SplitPathVersion(path)
	if !ok {
		return "", nil
	}
	sep := "/v"
	if strings.HasPrefix(path, "gopkg.in/") {
		sep = ".v"
		major = strings.TrimSuffix(major, "-unstable")
	}
	n := 1
	if major != "" {
		n, _ = strconv.Atoi(major[2:])
	}
	// +incompatible releases already used majors past the path's own.
	for _, v := range versions {
		if m, err := strconv.Atoi(strings.TrimPrefix(semver.Major(v), "v")); err == nil && m > n {
			n = m
		}
	}
	latest := ""
	for next := n + 1; next <= n+maxSuccessorProbes; next++ {
		candidate := prefix + sep + strconv.Itoa(next)
		v, err := c.latestOf(ctx, proxy, candidate)
		if err != nil {
			return "", err
		}
		if v == "" {
			break
		}
		latest = candidate + " " + v
		if found != nil {
			found(latest)
		}
	}
	return latest, nil
}

// versionFile fetches one document of path at version from proxy: "info"
// or "mod". A missing document is errNotFound.
func (c *proxyClient) versionFile(ctx context.Context, proxy, path, version, ext string) ([]byte, error) {
	target, err := versionFileURL(proxy, path, version, ext)
	if err != nil {
		return nil, err
	}
	return c.files.Get(ctx, fetch.Key(fetch.Request{URL: target}), func(ctx context.Context, _ *[]byte) ([]byte, error) {
		return c.get(ctx, target)
	})
}

// versionFileURL is where proxy serves one document of path at version.
func versionFileURL(proxy, path, version, ext string) (string, error) {
	escaped, err := module.EscapePath(path)
	if err != nil {
		return "", fmt.Errorf("invalid module path: %w", err)
	}
	ev, err := module.EscapeVersion(version)
	if err != nil {
		return "", fmt.Errorf("invalid version: %w", err)
	}
	return proxy + "/" + escaped + "/@v/" + ev + "." + ext, nil
}

// cachedGoLine is goLine for a go.mod already fetched, without fetching
// it. ok is false when it has not been fetched or cannot be read.
func (c *proxyClient) cachedGoLine(proxy, path, version string) (line string, ok bool) {
	target, err := versionFileURL(proxy, path, version, "mod")
	if err != nil {
		return "", false
	}
	body, ok := c.files.Peek(fetch.Key(fetch.Request{URL: target}))
	if !ok {
		return "", false
	}
	return parseGoLine(path, version, body)
}

// parseGoLine reads the go directive of version's go.mod as a go/version
// string ("go1.22"), or "" when it has none. ok is false when the file
// cannot be read.
func parseGoLine(path, version string, body []byte) (string, bool) {
	f, err := modfile.ParseLax(path+"@"+version+"/go.mod", body, nil)
	if err != nil {
		return "", false
	}
	if f.Go == nil {
		return "", true
	}
	return "go" + f.Go.Version, true
}

// versionInfo is what version's .info says: when it was published, and the
// repository URL its Origin names (an https URL only). Both are zero when the
// proxy does not say.
func (c *proxyClient) versionInfo(ctx context.Context, proxy, path, version string) (time.Time, string, error) {
	body, err := c.versionFile(ctx, proxy, path, version, "info")
	if err != nil {
		return time.Time{}, "", err
	}
	var doc struct {
		Time   time.Time
		Origin struct{ URL string }
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return time.Time{}, "", nil
	}
	origin := ""
	if u, err := url.Parse(doc.Origin.URL); err == nil && u.Scheme == "https" && u.User == nil && u.Host != "" {
		origin = strings.TrimSuffix(doc.Origin.URL, ".git")
	}
	return doc.Time, origin, nil
}

// goLine is the go directive of version's go.mod as proxy serves it, as a
// go/version string ("go1.22"), or "" when it has none.
func (c *proxyClient) goLine(ctx context.Context, proxy, path, version string) (string, error) {
	body, err := c.versionFile(ctx, proxy, path, version, "mod")
	if err != nil {
		return "", err
	}
	f, err := modfile.ParseLax(path+"@"+version+"/go.mod", body, nil)
	if err != nil {
		return "", err
	}
	if f.Go == nil {
		return "", nil
	}
	return "go" + f.Go.Version, nil
}

// errDirect is a module no proxy before GOPROXY's "direct" serves: the go
// command would fetch it from version control, which guget does not do.
var errDirect = errors.New("GOPROXY then falls back to direct, which guget does not fetch")

// try calls f with each proxy of r in turn, the way the go command's
// modfetch.TryProxies walks GOPROXY: it stops at the first success; a 404 or
// 410 moves on to the next entry, and so does any other error when "|"
// follows the entry; "direct" and "off" end the walk. It returns the proxy
// that answered. When none did, the error is the most useful one, as the go
// command ranks them: reaching direct, then a proxy's own failure, then
// "not found", naming every proxy that said so.
func (c *proxyClient) try(ctx context.Context, r route, f func(proxy string) error) (string, error) {
	if len(r.proxies) == 0 {
		return "", errors.New(r.reason)
	}
	var notFound []string
	var failure error
	end := ""
	for _, spec := range r.proxies {
		if !spec.isProxy() {
			end = spec.url
			break
		}
		err := f(spec.url)
		if err == nil {
			return spec.url, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		nf := errors.Is(err, errNotFound)
		if nf {
			notFound = append(notFound, proxyHost(spec.url))
		} else {
			failure = err
		}
		if !nf && !spec.fallBackOnError {
			break
		}
	}
	where := strings.Join(notFound, ", ")
	switch {
	case end == "direct" && failure != nil:
		return "", fmt.Errorf("%w; %w", failure, errDirect)
	case end == "direct" && where != "":
		return "", fmt.Errorf("%w on %s; %w", errNotFound, where, errDirect)
	case end == "direct":
		return "", errDirect
	case failure != nil:
		return "", failure
	case end == "off":
		return "", fmt.Errorf("%w on %s, and GOPROXY then says off", errNotFound, where)
	}
	return "", fmt.Errorf("%w on %s", errNotFound, where)
}

// lookupModule fetches what the first proxy of r that has path says about
// it, and names that proxy.
func (c *proxyClient) lookupModule(ctx context.Context, r route, path string) (string, *moduleInfo, error) {
	var info *moduleInfo
	proxy, err := c.try(ctx, r, func(proxy string) error {
		var err error
		info, err = c.module(ctx, proxy, path)
		return err
	})
	return proxy, info, err
}

func (c *proxyClient) get(ctx context.Context, target string) ([]byte, error) {
	return c.getLimit(ctx, target, 0)
}

// getLimit is get with a body limit other than the client's (0 keeps it).
func (c *proxyClient) getLimit(ctx context.Context, target string, maxBody int64) ([]byte, error) {
	if strings.HasPrefix(target, "file:") {
		return readFileURL(target)
	}
	req := fetch.Request{URL: target, MaxBody: maxBody}
	sent, err := c.auth.headers(ctx, target)
	if err != nil {
		return nil, err
	}
	withHeaders(&req, sent)
	resp, err := c.fetch.Do(ctx, req)
	var fe *fetch.Error
	if errors.As(err, &fe) && fe.StatusCode >= 400 && fe.StatusCode < 500 {
		if h, ok := c.auth.retry(ctx, target, fe.StatusCode, fe.Reason, sent); ok {
			req = fetch.Request{URL: target, MaxBody: maxBody}
			withHeaders(&req, h)
			resp, err = c.fetch.Do(ctx, req)
		}
	}
	if fetch.IsNotFound(err) {
		return nil, errNotFound
	}
	if errors.As(err, &fe) && (fe.StatusCode == http.StatusUnauthorized || fe.StatusCode == http.StatusForbidden) {
		// As every ecosystem words a refusal: whether credentials went.
		noted := *fe
		noted.Reason += map[bool]string{false: " (credentials missing)", true: " (credentials refused)"}[req.Auth != ""]
		return nil, &noted
	}
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// withHeaders puts GOAUTH headers on req: Authorization as req.Auth, which
// fetch keeps out of errors and cache keys, the rest as headers.
func withHeaders(req *fetch.Request, h http.Header) {
	for name, values := range h {
		if http.CanonicalHeaderKey(name) == "Authorization" && len(values) > 0 {
			req.Auth = values[0]
			continue
		}
		if req.Header == nil {
			req.Header = http.Header{}
		}
		req.Header[name] = values
	}
}

// readFileURL reads a file:// GOPROXY document from disk; a missing one is
// errNotFound, as the go command treats it.
func readFileURL(target string) ([]byte, error) {
	u, err := url.Parse(target)
	if err != nil {
		return nil, err
	}
	p := filepath.FromSlash(u.Path)
	if runtime.GOOS == "windows" && len(u.Path) > 2 && u.Path[0] == '/' && u.Path[2] == ':' {
		p = filepath.FromSlash(u.Path[1:]) // file:///C:/dir is C:\dir
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("%s: cannot read %s", redact(target), filepath.Base(p))
	}
	return data, nil
}

// describe turns a proxy failure into a short message naming the proxy's
// host, never its credentials.
func describe(proxy string, err error) error {
	var fe *fetch.Error
	switch {
	case fetch.IsContext(err):
		return err
	case errors.Is(err, errNotFound):
		return fmt.Errorf("%w on %s", errNotFound, proxyHost(proxy))
	case errors.As(err, &fe):
		return err // already "host: reason"
	}
	return fmt.Errorf("%s: %v", proxyHost(proxy), err)
}

func pathMajor(path string) string {
	_, major, _ := module.SplitPathVersion(path)
	return major
}

func contains(values []string, target string) bool {
	for _, v := range values {
		if v == target {
			return true
		}
	}
	return false
}
