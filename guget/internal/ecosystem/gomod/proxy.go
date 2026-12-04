package gomod

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"time"
)

const (
	// cacheTTL is how long a proxy answer is reused across reloads.
	cacheTTL = 15 * time.Minute
	// maxConcurrentFetches bounds modules fetched at once.
	maxConcurrentFetches = 8
	// maxSuccessorProbes bounds how many majors past the current one guget
	// looks for.
	maxSuccessorProbes = 8
	maxBody            = 8 << 20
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
	// successor is "path/vN version" of the newest higher major found.
	successor string
}

type proxyClient struct {
	fetch *fetch.Client
	env   *goEnv

	netrcOnce sync.Once
	netrc     netrc

	// modules holds what each proxy says about each module path; latest
	// holds @latest probes. Both are keyed by fetch.Key of the module's
	// base URL, so a proxy's credentials are never part of a key.
	modules *fetch.Cache[*moduleInfo]
	latest  *fetch.Cache[*moduleInfo]
	// files holds a version's .info and .mod documents, which never change
	// once published, keyed by fetch.Key of their URL.
	files *fetch.Cache[[]byte]
}

func newProxyClient(doer ecosystem.HTTPDoer, env *goEnv) *proxyClient {
	return &proxyClient{fetch: fetch.New(fetch.Options{HTTP: doer, MaxBody: maxBody}), env: env,
		modules: fetch.NewCache[*moduleInfo](cacheTTL), latest: fetch.NewCache[*moduleInfo](cacheTTL),
		files: fetch.NewCache[[]byte](cacheTTL)}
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
	if latest != "" {
		if err := c.readModFile(ctx, proxy, escaped, path, latest, info); err != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	info.successor = c.successor(ctx, proxy, path, info.versions)
	if ctx.Err() != nil {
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
func (c *proxyClient) readModFile(ctx context.Context, proxy, escaped, path, version string, info *moduleInfo) error {
	ev, err := module.EscapeVersion(version)
	if err != nil {
		return err
	}
	body, err := c.get(ctx, proxy+"/"+escaped+"/@v/"+ev+".mod")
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

// successor looks for the module's next major versions, which live at other
// paths (/v2, /v3; .v2 for gopkg.in), and names the newest one found.
func (c *proxyClient) successor(ctx context.Context, proxy, path string, versions []string) string {
	prefix, major, ok := module.SplitPathVersion(path)
	if !ok {
		return ""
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
	found := ""
	for next := n + 1; next <= n+maxSuccessorProbes; next++ {
		candidate := prefix + sep + strconv.Itoa(next)
		v, err := c.latestOf(ctx, proxy, candidate)
		if err != nil || v == "" {
			break
		}
		found = candidate + " " + v
	}
	return found
}

// versionFile fetches one document of path at version from proxy: "info"
// or "mod". A missing document is errNotFound.
func (c *proxyClient) versionFile(ctx context.Context, proxy, path, version, ext string) ([]byte, error) {
	escaped, err := module.EscapePath(path)
	if err != nil {
		return nil, fmt.Errorf("invalid module path: %w", err)
	}
	ev, err := module.EscapeVersion(version)
	if err != nil {
		return nil, fmt.Errorf("invalid version: %w", err)
	}
	target := proxy + "/" + escaped + "/@v/" + ev + "." + ext
	return c.files.Get(ctx, fetch.Key(fetch.Request{URL: target}), func(ctx context.Context, _ *[]byte) ([]byte, error) {
		return c.get(ctx, target)
	})
}

// versionTime is when version of path was published, as its .info says;
// zero when the proxy does not say.
func (c *proxyClient) versionTime(ctx context.Context, proxy, path, version string) (time.Time, error) {
	body, err := c.versionFile(ctx, proxy, path, version, "info")
	if err != nil {
		return time.Time{}, err
	}
	var doc struct{ Time time.Time }
	if err := json.Unmarshal(body, &doc); err != nil {
		return time.Time{}, nil
	}
	return doc.Time, nil
}

func (c *proxyClient) get(ctx context.Context, target string) ([]byte, error) {
	req := fetch.Request{URL: target}
	if u, err := url.Parse(target); err == nil && u.User == nil {
		c.netrcOnce.Do(func() { c.netrc = readNetrc(c.env.netrcPath()) })
		if cred, ok := c.netrc[u.Hostname()]; ok {
			req.Auth = fetch.BasicAuth(cred[0], cred[1])
		}
	}
	resp, err := c.fetch.Do(ctx, req)
	if fetch.IsNotFound(err) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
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
