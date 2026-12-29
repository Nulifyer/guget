package feed

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/set"
	"github.com/nulifyer/guget/internal/timing"
)

type serviceIndex struct {
	Resources []struct {
		ID   string `json:"@id"`
		Type string `json:"@type"`
	} `json:"resources"`
}

type searchResponse struct {
	TotalHits IntOrString    `json:"totalHits"`
	Data      []SearchResult `json:"data"`
}

// IntOrString handles feeds (e.g. some Azure DevOps versions) that return
// totalHits as a JSON string ("42") instead of a number (42).
type IntOrString int

func (n *IntOrString) UnmarshalJSON(b []byte) error {
	// Try number first
	var i int
	if err := json.Unmarshal(b, &i); err == nil {
		*n = IntOrString(i)
		return nil
	}
	// Fall back to quoted string
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	parsed, err := strconv.Atoi(s)
	if err != nil {
		return fmt.Errorf("IntOrString: cannot parse %q as int", s)
	}
	*n = IntOrString(parsed)
	return nil
}

// SearchResult is what comes back from the NuGet search endpoint.
type SearchResult struct {
	ID          string        `json:"id"`
	Version     string        `json:"version"` // latest stable, or latest when searching prereleases
	Description string        `json:"description"`
	Authors     StringOrArray `json:"authors"`
	Tags        StringOrArray `json:"tags"`
	// TotalDownloads and Verified are nil when the source does not report
	// them; nuget.org reports both.
	TotalDownloads *int64          `json:"totalDownloads"`
	Verified       *bool           `json:"verified"`
	Versions       []searchVersion `json:"versions"`
	Source         string          `json:"-"` // set after search, not from JSON
	// Unconfirmed is set while the source has yet to say whether it has
	// the package, and which versions. Version is then empty.
	Unconfirmed bool `json:"-"`
}

type searchVersion struct {
	Version   string `json:"version"`
	Downloads int    `json:"downloads"`
}

// adoPackageResponse is the response from the Azure DevOps REST API packages endpoint.
type adoPackageResponse struct {
	Count int          `json:"count"`
	Value []adoPackage `json:"value"`
}

type adoPackage struct {
	ID          string       `json:"id"`   // GUID
	Name        string       `json:"name"` // package ID
	Description string       `json:"description"`
	Versions    []adoVersion `json:"versions"`
}

type adoVersion struct {
	Version string `json:"version"`
	// DirectUpstreamSourceID is the upstream source the feed took the
	// version from; empty for one published to the feed itself.
	DirectUpstreamSourceID string `json:"directUpstreamSourceId"`
}

// PackageVersion is an enriched version with semver + framework info.
type PackageVersion struct {
	SemVer            nugetversion.SemVer
	NugetOrgPublished time.Time                   // public feed date, retained separately from the selected source
	Published         time.Time                   // when this version was published
	Frameworks        []framework.TargetFramework // target frameworks this version supports
	Vulnerabilities   []PackageVulnerability      // CVE advisories for this specific version
	DependencyGroups  []DependencyGroup           // declared dependencies, for dep tree overlay
	// Unlisted versions stay visible (a project may already use one) but are
	// never chosen as a latest or default version.
	Unlisted bool
	// Deprecation is this version's registration deprecation, nil when the
	// source reports none. NuGet deprecates individual versions.
	Deprecation *PackageDeprecation
	// Source names the configured source this entry came from. When several
	// sources have the version, it is the first listed one in source order.
	Source string
}

// PackageDeprecation is one version's deprecation notice
// (PackageDeprecationMetadata in NuGet.Protocol).
type PackageDeprecation struct {
	Message            string
	Reasons            []string
	AlternatePackageID string
}

// PackageInfo is the full picture of a package.
type PackageInfo struct {
	ID             string
	LatestVersion  string
	Description    string
	Authors        set.Set[string]
	Tags           set.Set[string]
	ProjectURL     string           // from catalog entry (e.g. GitHub repo)
	RepositoryType string           // e.g. "git"
	RepositoryURL  string           // e.g. "https://github.com/owner/repo"
	Versions       []PackageVersion // sorted newest → oldest
	// Deprecated, DeprecationMessage, and AlternatePackageID describe the
	// version package-level metadata comes from (the newest listed stable
	// one). Installed-version decisions use PackageVersion.Deprecation.
	Deprecated         bool
	DeprecationMessage string
	AlternatePackageID string
	NugetOrgURL        string // set when package exists on nuget.org (even if found via another source)
}

// registrationIndex is returned by the RegistrationsBaseUrl endpoint.
type registrationIndex struct {
	Items []registrationPage `json:"items"`
}

type registrationPage struct {
	ID    string                    `json:"@id"`
	Items []registrationLeafWrapper `json:"items"` // nil if not inlined, must fetch page URL
	Lower string                    `json:"lower"`
	Upper string                    `json:"upper"`
}

type registrationLeafWrapper struct {
	CatalogEntry registrationLeaf `json:"catalogEntry"`
}

type registrationLeaf struct {
	ID               string                 `json:"id"`
	Version          string                 `json:"version"`
	Description      string                 `json:"description"`
	Authors          StringOrArray          `json:"authors"`
	Tags             StringOrArray          `json:"tags"`
	ProjectURL       string                 `json:"projectUrl"`
	Repository       *repositoryMeta        `json:"repository"`
	Listed           *bool                  `json:"listed"`
	Published        string                 `json:"published"`
	DependencyGroups []DependencyGroup      `json:"dependencyGroups"`
	Vulnerabilities  []PackageVulnerability `json:"vulnerabilities"`
	Deprecation      *deprecationRaw        `json:"deprecation"`
}

type repositoryMeta struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

type DependencyGroup struct {
	TargetFramework string              `json:"targetFramework"` // e.g. ".NETStandard2.0", "net6.0"
	Dependencies    []PackageDependency `json:"dependencies"`
}

type PackageDependency struct {
	ID    string `json:"id"`
	Range string `json:"range"`
}

// PackageVulnerability holds CVE advisory info for a specific package version.
type PackageVulnerability struct {
	AdvisoryURL string      `json:"advisoryUrl"`
	Severity    IntOrString `json:"severity"` // 0=low 1=moderate 2=high 3=critical
}

// ghsaID matches a path segment that is a GitHub Security Advisory id,
// such as GHSA-g98v-hv3f-hcfr.
var ghsaID = regexp.MustCompile(`(?i)/(GHSA(?:-[0-9a-z]{4}){3})(?:$|[/?#])`)

// AdvisoryID is the advisory's GHSA id, taken from AdvisoryURL, since
// NuGet's vulnerability data gives no id of its own; empty when no path
// segment of the URL is one. It is written as GitHub writes it:
// GHSA-g98v-hv3f-hcfr.
func (v PackageVulnerability) AdvisoryID() string {
	m := ghsaID.FindStringSubmatch(v.AdvisoryURL)
	if m == nil {
		return ""
	}
	return "GHSA" + strings.ToLower(m[1][len("GHSA"):])
}

// SeverityLabel returns a human-readable severity string.
func (v PackageVulnerability) SeverityLabel() string {
	switch int(v.Severity) {
	case 3:
		return "critical"
	case 2:
		return "high"
	case 1:
		return "moderate"
	default:
		return "low"
	}
}

type deprecationRaw struct {
	Message          string   `json:"message"`
	Reasons          []string `json:"reasons"`
	AlternatePackage struct {
		ID string `json:"id"`
	} `json:"alternatePackage"`
}

func (d *deprecationRaw) toDeprecation() *PackageDeprecation {
	if d == nil {
		return nil
	}
	return &PackageDeprecation{Message: d.Message, Reasons: append([]string(nil), d.Reasons...), AlternatePackageID: d.AlternatePackage.ID}
}

// ErrPackageNotFound reports that a source has no version of a package. It
// is an answer, not a source failure.
var ErrPackageNotFound = ecosystem.ErrPackageNotFound

// authTransport injects Basic Auth and, like NuGet restore, asks credential
// providers when a feed answers 401 or 403. A host a feed redirects to gets
// the credentials only when it asks for them.
type authTransport struct {
	base       http.RoundTripper
	sourceURL  string
	sourceName string
	mu         sync.Mutex
	username   string
	password   string
	provOnce   sync.Once // ensures the credential provider is invoked at most once
	retried    bool      // true after a cache-clear retry has been attempted
}

func newAuthTransport(source nugetconfig.Source) *authTransport {
	username := source.Username
	// GitHub Packages serves public packages to Basic Auth user "nobody"
	// with an empty password, but rejects anonymous requests.
	if username == "" && source.Password == "" && strings.Contains(strings.ToLower(source.URL), "nuget.pkg.github.com") {
		username = "nobody"
	}
	return &authTransport{
		// A command that runs updates inside it asks each URL once.
		base:       fetch.MemoTransport(timing.Transport(sourceTransport(source.Proxy))),
		sourceURL:  source.URL,
		sourceName: source.Name,
		username:   username,
		password:   source.Password,
	}
}

// firstRequest is the request whose redirects led to req, or req itself.
func firstRequest(req *http.Request) *http.Request {
	for req.Response != nil && req.Response.Request != nil {
		req = req.Response.Request
	}
	return req
}

func isAuthChallenge(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden
}

// authFailure stands in for a challenge response whose body was consumed.
func authFailure(status int) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Body:       http.NoBody,
		Header:     make(http.Header),
	}
}

func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.mu.Lock()
	user, pass := t.username, t.password
	t.mu.Unlock()

	// Clone so we never mutate the caller's request.
	req = req.Clone(req.Context())
	if first := firstRequest(req); first.URL.Host != req.URL.Host {
		// Redirected to another host, such as the storage behind a feed:
		// like NuGet restore, send the credentials only when that host
		// answers 401, and never from https to http.
		resp, err := t.base.RoundTrip(req)
		if err != nil || resp.StatusCode != http.StatusUnauthorized || first.URL.Scheme == "https" && req.URL.Scheme != "https" {
			return resp, err
		}
		resp.Body.Close()
	}
	if user != "" || pass != "" {
		logging.Trace("[%s] sending Basic Auth (username=%q, password=%d chars)", t.sourceName, user, len(pass))
		req.SetBasicAuth(user, pass)
	} else {
		logging.Trace("[%s] no credentials available, sending unauthenticated request", t.sourceName)
	}

	resp, err := t.base.RoundTrip(req)
	if err != nil || !isAuthChallenge(resp.StatusCode) {
		return resp, err
	}

	// Ask a credential provider (once per transport lifetime).
	status := resp.StatusCode
	logging.Trace("[%s] got %d, invoking credential provider", t.sourceName, status)
	resp.Body.Close()

	var providerCred *sourceCredential
	t.provOnce.Do(func() {
		cred, provErr := fetchFromCredentialProvider(t.sourceURL, t.sourceName, false)
		if provErr != nil {
			logging.Debug("[%s] credential provider: %v", t.sourceName, provErr)
			return
		}
		t.mu.Lock()
		t.username = cred.Username
		t.password = cred.Password
		t.mu.Unlock()
		providerCred = cred
	})

	if providerCred == nil {
		// Provider not available or already tried and failed — surface the challenge.
		return authFailure(status), nil
	}

	// Retry with the provider-supplied credentials.
	resp2, err2 := t.doAuthenticatedRequest(req, providerCred)
	if err2 != nil || !isAuthChallenge(resp2.StatusCode) {
		return resp2, err2
	}

	// Still rejected — the cached token may be stale. Clear the credential provider
	// cache, re-invoke with IsRetry=true to force a fresh token, and try once more.
	t.mu.Lock()
	alreadyRetried := t.retried
	t.retried = true
	t.mu.Unlock()

	if alreadyRetried {
		return resp2, nil
	}

	status = resp2.StatusCode
	logging.Debug("[%s] provider credentials returned %d, clearing cache and retrying", t.sourceName, status)
	resp2.Body.Close()
	clearCredentialProviderCache()

	cred, provErr := fetchFromCredentialProvider(t.sourceURL, t.sourceName, true)
	if provErr != nil {
		logging.Debug("[%s] credential provider retry: %v", t.sourceName, provErr)
		return authFailure(status), nil
	}

	t.mu.Lock()
	t.username = cred.Username
	t.password = cred.Password
	t.mu.Unlock()

	return t.doAuthenticatedRequest(req, cred)
}

// doAuthenticatedRequest creates a new request with Basic Auth and sends it.
func (t *authTransport) doAuthenticatedRequest(origReq *http.Request, cred *sourceCredential) (*http.Response, error) {
	req, err := http.NewRequestWithContext(origReq.Context(), origReq.Method, origReq.URL.String(), nil)
	if err != nil {
		return nil, err
	}
	for k, v := range origReq.Header {
		req.Header[k] = v
	}
	req.SetBasicAuth(cred.Username, cred.Password)
	return t.base.RoundTrip(req)
}

// adoFeedResponse is the response from the Get Feed API.
type adoFeedResponse struct {
	UpstreamSources []adoUpstreamSource `json:"upstreamSources"`
}

type adoUpstreamSource struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Location string `json:"location"`
	Type     string `json:"upstreamSourceType"`
	Status   string `json:"status"`
}

// NugetService talks to a single NuGet v3 feed.
type NugetService struct {
	deferred       *deferredNugetService
	sourceURL      string
	sourceName     string
	client         *http.Client
	proxy          nugetconfig.Proxy
	searchBase     string         // resolved from service index
	regBase        string         // RegistrationsBaseUrl
	flatBase       string         // PackageBaseAddress (flat container for .nupkg/.nuspec)
	detailTemplate string         // PackageDetailsUriTemplate (e.g. "https://.../packages/{id}/{version}")
	adoSearchBase  string         // Azure DevOps REST API base (faster alternative to SearchQueryService)
	adoUpstreams   []*adoUpstream // public NuGet upstream sources discovered from ADO feed config
	// key is sourceKey of the source the service was made for, "" for one
	// made from endpoints alone.
	key string
}

// Endpoints are a source's resolved V3 endpoints, for a service that does
// not read its service index.
type Endpoints struct {
	SourceName string
	SourceURL  string
	SearchBase string // SearchQueryService
	RegBase    string // RegistrationsBaseUrl
	FlatBase   string // PackageBaseAddress
	Client     *http.Client
}

// NewServiceWithEndpoints returns a service for endpoints already known.
func NewServiceWithEndpoints(e Endpoints) *NugetService {
	return &NugetService{
		sourceName: e.SourceName,
		sourceURL:  e.SourceURL,
		searchBase: e.SearchBase,
		regBase:    e.RegBase,
		flatBase:   e.FlatBase,
		client:     e.Client,
	}
}

// Resolve returns the service with its endpoints discovered. A service from
// NewDeferredNugetService reads its service index on the first call and
// shares the result; any other service is returned as it is.
func (s *NugetService) Resolve(ctx context.Context) (*NugetService, error) {
	if s.deferred == nil {
		return s, nil
	}
	return s.deferred.resolve(ctx)
}

func (s *NugetService) SourceName() string { return s.sourceName }
func (s *NugetService) SourceURL() string  { return s.sourceURL }

// DeduplicateADOUpstreams removes upstream source URLs from ADO services
// that are already covered by another configured NugetService. This prevents
// searching the same source twice (e.g. nuget.org configured as a standalone
// source AND discovered as an ADO feed upstream).
func DeduplicateADOUpstreams(services []*NugetService) {
	// Collect all non-ADO source URLs so we can match against them.
	configuredURLs := make(map[string]bool, len(services))
	for _, svc := range services {
		configuredURLs[strings.ToLower(strings.TrimRight(svc.sourceURL, "/"))] = true
	}

	for _, svc := range services {
		if len(svc.adoUpstreams) == 0 {
			continue
		}
		filtered := svc.adoUpstreams[:0]
		for _, u := range svc.adoUpstreams {
			key := strings.ToLower(strings.TrimRight(u.service.sourceURL, "/"))
			if configuredURLs[key] {
				logging.Debug("[%s] skipping upstream %s (already a configured source)", svc.sourceName, u.service.sourceURL)
				continue
			}
			filtered = append(filtered, u)
		}
		svc.adoUpstreams = filtered
	}
}

// PackageURL returns a browsable web URL for the given package, or "" if unknown.
// projectURL is the package's ProjectURL metadata (may be empty).
func (s *NugetService) PackageURL(id, version, projectURL string) string {
	if s.deferred != nil {
		if ready := s.deferred.ready(); ready != nil {
			return ready.PackageURL(id, version, projectURL)
		}
		return inferPackageURL(s.sourceURL, id, version, projectURL)
	}
	if s.detailTemplate != "" {
		u := strings.NewReplacer("{id}", id, "{version}", version).Replace(s.detailTemplate)
		// Strip query params like ?_src=template
		if i := strings.Index(u, "?"); i >= 0 {
			u = u[:i]
		}
		return u
	}
	return inferPackageURL(s.sourceURL, id, version, projectURL)
}

// adoFeedInfo holds the parsed components of an Azure DevOps Artifacts feed URL.
type adoFeedInfo struct {
	Org     string // Azure DevOps organisation
	Project string // project (may be empty for org-scoped feeds)
	Feed    string // feed name
}

// feedsBaseURL returns the feeds.dev.azure.com REST API prefix for this feed,
// e.g. "https://feeds.dev.azure.com/myorg" or "https://feeds.dev.azure.com/myorg/myproject".
func (a *adoFeedInfo) feedsBaseURL() string {
	base := "https://feeds.dev.azure.com/" + a.Org
	if a.Project != "" {
		base += "/" + a.Project
	}
	return base
}

// parseADOFeedURL extracts org, project, and feed name from an Azure DevOps
// Artifacts feed URL. It recognises two host forms:
//
//	https://pkgs.dev.azure.com/{org}[/{project}]/_packaging/{feed}/...
//	https://{org}.pkgs.visualstudio.com[/{project}]/_packaging/{feed}/...
//
// Returns nil if the URL is not an ADO Artifacts feed.
func parseADOFeedURL(sourceURL string) *adoFeedInfo {
	u, err := url.Parse(sourceURL)
	if err != nil {
		return nil
	}
	host := strings.ToLower(u.Hostname())

	var org string
	var pathSegments []string

	switch {
	case host == "pkgs.dev.azure.com":
		// Path: /{org}[/{project}]/_packaging/{feed}/...
		pathSegments = strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(pathSegments) < 1 {
			return nil
		}
		org = pathSegments[0]
		pathSegments = pathSegments[1:] // remaining: [{project}/]_packaging/{feed}/...

	case strings.HasSuffix(host, ".pkgs.visualstudio.com"):
		// Host: {org}.pkgs.visualstudio.com
		org = host[:len(host)-len(".pkgs.visualstudio.com")]
		pathSegments = strings.Split(strings.Trim(u.Path, "/"), "/")

	default:
		return nil
	}

	// Find _packaging/{feed} in the remaining path segments.
	for i, seg := range pathSegments {
		if strings.EqualFold(seg, "_packaging") && i+1 < len(pathSegments) {
			info := &adoFeedInfo{Org: org, Feed: pathSegments[i+1]}
			// Everything before _packaging is the project (if any).
			if i > 0 {
				info.Project = strings.Join(pathSegments[:i], "/")
			}
			return info
		}
	}
	return nil
}

// inferPackageURL constructs a browsable package URL for known hosting services
// based on the source's API URL pattern.
func inferPackageURL(sourceURL, id, version, projectURL string) string {
	lower := strings.ToLower(sourceURL)

	// Azure DevOps Artifacts:
	// https://pkgs.dev.azure.com/{org}[/{project}]/_packaging/{feed}/nuget/v3/index.json
	// https://{org}.pkgs.visualstudio.com/_packaging/{feed}/nuget/v3/index.json
	// → https://dev.azure.com/{org}[/{project}]/_artifacts/feed/{feed}/NuGet/{id}/overview/{version}
	if ado := parseADOFeedURL(sourceURL); ado != nil {
		webBase := "https://dev.azure.com/" + ado.Org
		if ado.Project != "" {
			webBase += "/" + ado.Project
		}
		return webBase + "/_artifacts/feed/" + ado.Feed + "/NuGet/" + id + "/overview/" + version
	}

	// MyGet:
	// https://www.myget.org/F/{feed}/api/v3/index.json
	// → https://www.myget.org/feed/{feed}/package/nuget/{id}/{version}
	if strings.Contains(lower, "myget.org/f/") {
		if idx := strings.Index(lower, "/f/"); idx >= 0 {
			base := sourceURL[:idx] // e.g. "https://www.myget.org"
			rest := sourceURL[idx+len("/F/"):]
			feed := rest
			if sl := strings.Index(feed, "/"); sl >= 0 {
				feed = feed[:sl]
			}
			return base + "/feed/" + feed + "/package/nuget/" + id + "/" + version
		}
	}

	// GitHub Packages:
	// https://nuget.pkg.github.com/{owner}/index.json
	// → https://github.com/{owner}/{repo}/pkgs/nuget/{package}
	if strings.Contains(lower, "nuget.pkg.github.com") {
		owner := extractGitHubOwner(sourceURL)
		if owner == "" {
			return ""
		}
		// Try to derive {owner}/{repo} from ProjectURL for a direct package link.
		if projectURL != "" {
			projLower := strings.ToLower(projectURL)
			if strings.Contains(projLower, "github.com/") {
				idx := strings.Index(projLower, "github.com/")
				ownerRepo := projectURL[idx+len("github.com/"):]
				ownerRepo = strings.TrimRight(ownerRepo, "/")
				parts := strings.SplitN(ownerRepo, "/", 3)
				if len(parts) >= 2 {
					return "https://github.com/" + parts[0] + "/" + parts[1] + "/pkgs/nuget/" + id
				}
			}
		}
		// Fallback: link to the owner's packages filtered by this package name.
		return "https://github.com/" + owner + "?tab=packages&q=" + id + "&type=nuget"
	}

	return ""
}

// extractGitHubOwner returns the owner from a GitHub Packages NuGet source URL,
// e.g. "https://nuget.pkg.github.com/Nulifyer/index.json" → "Nulifyer".
func extractGitHubOwner(sourceURL string) string {
	lower := strings.ToLower(sourceURL)
	idx := strings.Index(lower, "nuget.pkg.github.com")
	if idx < 0 {
		return ""
	}
	after := sourceURL[idx+len("nuget.pkg.github.com"):]
	after = strings.TrimLeft(after, "/")
	if sl := strings.Index(after, "/"); sl > 0 {
		return after[:sl]
	}
	return after
}

// githubClient is a shared HTTP client for GitHub API calls with a timeout.
var githubClient = &http.Client{Transport: timing.Transport(nil), Timeout: 15 * time.Second}

type ghPackageResponse struct {
	Repository struct {
		FullName string `json:"full_name"`
		HTMLURL  string `json:"html_url"`
	} `json:"repository"`
}

func (s *NugetService) fetchGitHubPackageContext(ctx context.Context, owner, packageName string) *ghPackageResponse {
	// Extract the PAT from the auth transport for Bearer auth to the GitHub REST API.
	at, _ := s.client.Transport.(*authTransport)
	if at == nil {
		return nil
	}
	at.mu.Lock()
	token := at.password
	at.mu.Unlock()
	if token == "" {
		return nil
	}

	// Try user endpoint first, then org endpoint.
	for _, tmpl := range []string{
		"https://api.github.com/users/%s/packages/nuget/%s",
		"https://api.github.com/orgs/%s/packages/nuget/%s",
	} {
		apiURL := fmt.Sprintf(tmpl, owner, packageName)
		req, err := http.NewRequestWithContext(ctx, "GET", apiURL, nil)
		if err != nil {
			continue
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := githubClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			if resp != nil {
				resp.Body.Close()
			}
			continue
		}
		var ghResp ghPackageResponse
		decErr := json.NewDecoder(resp.Body).Decode(&ghResp)
		resp.Body.Close()
		if decErr == nil && ghResp.Repository.HTMLURL != "" {
			return &ghResp
		}
	}
	return nil
}

// projectOrRepoURL returns projectUrl if set, otherwise falls back to the
// repository URL from the catalog entry (common on GitHub Packages).
func projectOrRepoURL(leaf *registrationLeaf) string {
	if leaf.ProjectURL != "" {
		return leaf.ProjectURL
	}
	if leaf.Repository != nil && leaf.Repository.URL != "" {
		return leaf.Repository.URL
	}
	return ""
}

// NewNugetService creates and initialises a service for the given NugetSource.
func NewNugetService(source nugetconfig.Source) (*NugetService, error) {
	return NewNugetServiceContext(context.Background(), source)
}

func NewNugetServiceContext(ctx context.Context, source nugetconfig.Source) (*NugetService, error) {
	if !strings.HasPrefix(strings.ToLower(source.URL), "http://") && !strings.HasPrefix(strings.ToLower(source.URL), "https://") {
		return nil, fmt.Errorf("source is restore-only; metadata browsing requires an HTTP(S) NuGet V3 service index")
	}
	svc := &NugetService{
		sourceURL:  source.URL,
		sourceName: source.Name,
		client:     newSourceHTTPClient(source, 15*time.Second),
		proxy:      source.Proxy,
		key:        sourceKey(source),
	}
	if err := svc.resolveEndpointsContext(ctx, svc.key); err != nil {
		return nil, err
	}
	return svc, nil
}

func (s *NugetService) resolveEndpointsContext(ctx context.Context, key string) error {
	idx, err := readServiceIndex(ctx, s, key)
	if err != nil {
		var syntax *json.SyntaxError
		var mistyped *json.UnmarshalTypeError
		switch {
		case errors.Is(err, errXMLResponse):
			return errNuGetV2Feed
		case errors.As(err, &syntax) || errors.As(err, &mistyped) || errors.Is(err, io.ErrUnexpectedEOF):
			return fmt.Errorf("%w: %v", errNotServiceIndex, err)
		}
		return fmt.Errorf("fetching service index: %w", err)
	}
	var searchVer, regVer nugetversion.SemVer
	for _, r := range idx.Resources {
		logging.Trace("[%s] service index resource: type=%q id=%q", s.sourceName, r.Type, r.ID)
		switch {
		case strings.HasPrefix(r.Type, "SearchQueryService"):
			if v := resourceTypeVersion(r.Type); s.searchBase == "" || v.IsNewerThan(searchVer) {
				s.searchBase = r.ID
				searchVer = v
			}
		case strings.HasPrefix(r.Type, "RegistrationsBaseUrl"):
			if v := resourceTypeVersion(r.Type); s.regBase == "" || v.IsNewerThan(regVer) {
				s.regBase = r.ID
				regVer = v
			}
		case strings.HasPrefix(r.Type, "PackageBaseAddress"):
			s.flatBase = strings.TrimSuffix(r.ID, "/")
		case strings.HasPrefix(r.Type, "PackageDetailsUriTemplate"):
			s.detailTemplate = r.ID
		}
	}
	if s.searchBase == "" {
		// Not fatal — exact lookups use the registration index directly.
		// Interactive search will be unavailable for this source.
		logging.Warn("[%s] SearchQueryService not found in service index — search unavailable", s.sourceName)
	}
	if s.regBase == "" {
		if len(idx.Resources) == 0 {
			return errNuGetV2Feed
		}
		return fmt.Errorf("%w: it lists no RegistrationsBaseUrl", errNotServiceIndex)
	}
	// Ensure trailing slash so callers can simply append path segments.
	if !strings.HasSuffix(s.regBase, "/") {
		s.regBase += "/"
	}
	// Azure DevOps Artifacts: build the faster REST API search URL.
	// The NuGet SearchQueryService (query2) on ADO feeds can take 25-30 s due
	// to upstream source fan-out; the ADO REST API responds in < 1 s.
	// REST API: https://feeds.dev.azure.com/{org}[/{project}]/_apis/packaging/Feeds/{feed}/packages
	if ado := parseADOFeedURL(s.sourceURL); ado != nil {
		feedsBase := ado.feedsBaseURL()
		s.adoSearchBase = feedsBase + "/_apis/packaging/Feeds/" + ado.Feed + "/packages"
		logging.Debug("[%s] ADO REST API search: %s", s.sourceName, s.adoSearchBase)

		// Query the Get Feed API to discover NuGet upstream sources.
		// If the feed mirrors nuget.org (or other public feeds), we search
		// those directly in parallel instead of using the slow query2 endpoint.
		feedURL := feedsBase + "/_apis/packaging/Feeds/" + ado.Feed + "?api-version=7.1"
		var feedResp adoFeedResponse
		if err := s.getJSONContext(ctx, feedURL, &feedResp); err != nil {
			logging.Debug("[%s] could not fetch feed config (upstream detection skipped): %v", s.sourceName, err)
		} else {
			for _, us := range feedResp.UpstreamSources {
				if strings.EqualFold(us.Protocol, "nuget") && strings.EqualFold(us.Type, "public") && us.Location != "" {
					logging.Debug("[%s] discovered NuGet upstream: %s (%s)", s.sourceName, us.Name, us.Location)
					upstream, err := newADOUpstream(us, s.proxy)
					if err != nil {
						logging.Debug("[%s] upstream %s cannot be searched: %v", s.sourceName, us.Name, err)
						continue
					}
					s.adoUpstreams = append(s.adoUpstreams, upstream)
				}
			}
		}
	}

	logging.Debug("[%s] endpoints resolved: search=%s reg=%s", s.sourceName, s.searchBase, s.regBase)
	return nil
}

// Search returns up to take results matching the given query string.
// For Azure DevOps feeds, it uses the ADO REST API which is significantly
// faster than the NuGet SearchQueryService (query2) endpoint.
func (s *NugetService) Search(query string, take int) ([]SearchResult, error) {
	return s.SearchContext(context.Background(), query, take)
}

func (s *NugetService) SearchContext(ctx context.Context, query string, take int) ([]SearchResult, error) {
	return s.SearchOptionsContext(ctx, query, take, false)
}

// SearchOptionsContext searches with prereleases included when prerelease
// is set; each result's Version is then the newest version, prerelease or
// not, as the search service reports it.
func (s *NugetService) SearchOptionsContext(ctx context.Context, query string, take int, prerelease bool) ([]SearchResult, error) {
	return s.SearchProgressContext(ctx, query, SearchOptions{Take: take, Prerelease: prerelease}, nil)
}

// SearchOptions are the options of a search.
type SearchOptions struct {
	// Take is the most results each place asked gives.
	Take int
	// Prerelease includes prereleases, as in SearchOptionsContext.
	Prerelease bool
	// PrivateQuery says the query names a private package, so only the
	// source itself may hear it, not a public upstream of it.
	PrivateQuery bool
}

// SearchProgressContext searches the source and returns its results. A
// source that finds packages before it knows their versions, an Azure
// DevOps feed with upstream sources, calls report with everything found so
// far whenever that changes, one call at a time, with the results it has
// yet to confirm marked Unconfirmed. Each call replaces the one before: a
// result the source turns out not to have is gone from the next. No result
// returned is Unconfirmed. report may be nil.
func (s *NugetService) SearchProgressContext(ctx context.Context, query string, opts SearchOptions, report func([]SearchResult)) ([]SearchResult, error) {
	results, err := s.searchProgress(ctx, query, opts, report)
	if err != nil && ctx.Err() == nil {
		var named *SourceError
		if !errors.As(err, &named) {
			err = &SourceError{Source: s.sourceName, Err: err}
		}
	}
	return results, err
}

// SourceError is a source's failure, naming the source by its NuGet.Config
// key. Its text is the failure's own.
type SourceError struct {
	Source string
	Err    error
}

func (e *SourceError) Error() string { return e.Err.Error() }
func (e *SourceError) Unwrap() error { return e.Err }

func (s *NugetService) searchProgress(ctx context.Context, query string, opts SearchOptions, report func([]SearchResult)) ([]SearchResult, error) {
	if s.deferred != nil {
		ready, err := s.deferred.resolve(ctx)
		if err != nil {
			return nil, err
		}
		return ready.SearchProgressContext(ctx, query, opts, report)
	}
	if s.adoSearchBase != "" {
		return s.searchADO(ctx, query, opts, report)
	}
	take, prerelease := opts.Take, opts.Prerelease
	logging.Debug("[%s] search query=%q take=%d prerelease=%v", s.sourceName, query, take, prerelease)
	params := url.Values{}
	params.Set("q", query)
	params.Set("take", strconv.Itoa(take))
	params.Set("prerelease", strconv.FormatBool(prerelease))
	params.Set("semVerLevel", "2.0.0")
	var resp searchResponse
	if s.searchBase == "" {
		return nil, fmt.Errorf("source %q does not advertise SearchQueryService", s.sourceName)
	}
	if err := s.getJSONContext(ctx, s.searchBase+"?"+params.Encode(), &resp); err != nil {
		return nil, err
	}
	logging.Debug("[%s] search returned %d results", s.sourceName, len(resp.Data))
	return resp.Data, nil
}

func (s *NugetService) searchADOLocalContext(ctx context.Context, query string, take int) ([]SearchResult, error) {
	// Build URL manually — url.Values.Encode() would percent-encode the "$"
	// in OData parameters like $top, which the ADO API does not accept.
	searchURL := s.adoSearchBase +
		"?packageNameQuery=" + url.QueryEscape(query) +
		"&$top=" + strconv.Itoa(take) +
		"&includeDescription=true" +
		"&api-version=7.1-preview.1"

	var resp adoPackageResponse
	if err := s.getJSONContext(ctx, searchURL, &resp); err != nil {
		return nil, fmt.Errorf("ADO REST API search: %w", err)
	}

	results := make([]SearchResult, 0, len(resp.Value))
	for _, pkg := range resp.Value {
		latest := ""
		versions := make([]searchVersion, 0, len(pkg.Versions))
		for _, v := range pkg.Versions {
			versions = append(versions, searchVersion{Version: v.Version})
			if latest == "" {
				latest = v.Version
			}
		}
		results = append(results, SearchResult{
			ID:          pkg.Name,
			Version:     latest,
			Description: pkg.Description,
			Versions:    versions,
		})
	}
	logging.Debug("[%s] ADO local search returned %d results", s.sourceName, len(results))
	return results, nil
}

// SearchExact looks up a package by its exact ID using the registration index
// directly. This avoids the search API entirely, which is more reliable across
// feed types (e.g. Azure DevOps returns HTTP 500 from its search endpoint for
// packages not in the feed, whereas the registration endpoint returns 404).
func (s *NugetService) SearchExact(packageID string) (*PackageInfo, error) {
	return s.SearchExactContext(context.Background(), packageID)
}

func (s *NugetService) SearchExactContext(ctx context.Context, packageID string) (*PackageInfo, error) {
	if s.deferred != nil {
		ready, err := s.deferred.resolve(ctx)
		if err != nil {
			return nil, err
		}
		return ready.SearchExactContext(ctx, packageID)
	}
	searchStart := time.Now()
	logging.Debug("[%s] looking up %q via registration index", s.sourceName, packageID)
	regURL := fmt.Sprintf("%s%s/index.json", s.regBase, strings.ToLower(packageID))
	// A command that keeps its answers (fetch.Memo) reads a registration
	// once: the commands inside it get a copy of what the first one read.
	memo, kept := fetch.MemoFrom(ctx), ""
	if memo != nil && s.key != "" {
		kept = "nuget/registration\x00" + s.key + "\x00" + regURL + "\x00" + packageID
		if v, ok := memo.Kept(kept); ok {
			return v.(*PackageInfo).clone(), nil
		}
	}

	var regIdx registrationIndex
	if err := s.getJSONContext(ctx, regURL, &regIdx); err != nil {
		var he *httpStatusError
		if errors.As(err, &he) && he.Code == http.StatusNotFound {
			logging.Debug("[%s] %q not found (404)", s.sourceName, packageID)
			return nil, fmt.Errorf("package %q %w", packageID, ErrPackageNotFound)
		}
		return nil, err
	}

	logging.Trace("[%s] registration index for %q has %d page(s)", s.sourceName, packageID, len(regIdx.Items))

	var versions []PackageVersion
	// Metadata comes from the newest listed stable version, falling back to
	// the newest listed, newest stable, then newest version.
	var latestLeaf, latestStableLeaf, latestListedLeaf, latestListedStableLeaf *registrationLeaf
	newer := func(current *registrationLeaf, v nugetversion.SemVer) bool {
		return current == nil || v.IsNewerThan(nugetversion.ParseSemVer(current.Version))
	}

	if err := s.fetchRegistrationPages(ctx, regIdx.Items); err != nil {
		return nil, err
	}
	for _, page := range regIdx.Items {
		items := page.Items
		for i := range items {
			ce := &items[i].CatalogEntry
			sv := nugetversion.ParseSemVer(ce.Version)
			if !sv.IsValid() {
				logging.Debug("[%s] %q: skipping version %q that NuGet cannot parse", s.sourceName, packageID, ce.Version)
				continue
			}
			// "listed: false" hides a version from search, but it still
			// exists. Projects that already use it need its metadata and
			// deprecation notice, so it stays in the list. A missing value
			// means listed (NuGet PackageMetadataResourceV3).
			unlisted := ce.Listed != nil && !*ce.Listed
			if newer(latestLeaf, sv) {
				latestLeaf = ce
			}
			if !sv.IsPreRelease() && newer(latestStableLeaf, sv) {
				latestStableLeaf = ce
			}
			if !unlisted && newer(latestListedLeaf, sv) {
				latestListedLeaf = ce
			}
			if !unlisted && !sv.IsPreRelease() && newer(latestListedStableLeaf, sv) {
				latestListedStableLeaf = ce
			}
			seen := set.New[framework.FrameworkKey]()
			var frameworks []framework.TargetFramework
			for _, dg := range ce.DependencyGroups {
				framework := framework.ParsePackageFramework(dg.TargetFramework)
				if !seen.Contains(framework.Key()) {
					seen.Add(framework.Key())
					frameworks = append(frameworks, framework)
				}
			}
			published, _ := time.Parse(time.RFC3339, ce.Published)
			versions = append(versions, PackageVersion{
				SemVer:           sv,
				Published:        published,
				Frameworks:       frameworks,
				Vulnerabilities:  ce.Vulnerabilities,
				DependencyGroups: ce.DependencyGroups,
				Unlisted:         unlisted,
				Deprecation:      ce.Deprecation.toDeprecation(),
				Source:           s.sourceName,
			})
		}
	}

	if len(versions) == 0 || latestLeaf == nil {
		logging.Debug("[%s] %q has no versions in registration index", s.sourceName, packageID)
		return nil, fmt.Errorf("package %q %w", packageID, ErrPackageNotFound)
	}

	SortVersionsDesc(versions)

	meta := latestListedStableLeaf
	for _, fallback := range []*registrationLeaf{latestListedLeaf, latestStableLeaf, latestLeaf} {
		if meta == nil {
			meta = fallback
		}
	}

	authors := set.New[string]()
	for _, a := range meta.Authors {
		authors.Add(a)
	}
	tags := set.New[string]()
	for _, t := range meta.Tags {
		tags.Add(t)
	}

	logging.Debug("[%s] found %q: %d versions, latest stable=%s", s.sourceName, packageID, len(versions), meta.Version)

	// Prefer the caller-supplied casing (from the csproj) — some feeds
	// (e.g. GitHub Packages) return a lowercased id in their registration JSON.
	id := meta.ID
	if strings.EqualFold(id, packageID) && id != packageID {
		id = packageID
	}

	repoType, repoURL := "", ""
	if meta.Repository != nil {
		repoType = meta.Repository.Type
		repoURL = meta.Repository.URL
	}
	pkg := &PackageInfo{
		ID:             id,
		LatestVersion:  meta.Version,
		Description:    meta.Description,
		Authors:        authors,
		Tags:           tags,
		ProjectURL:     projectOrRepoURL(meta),
		RepositoryType: repoType,
		RepositoryURL:  repoURL,
		Versions:       versions,
	}
	// For GitHub Packages, call the GitHub API to resolve the source repo.
	if pkg.ProjectURL == "" {
		if owner := extractGitHubOwner(s.sourceURL); owner != "" {
			if ghPkg := s.fetchGitHubPackageContext(ctx, owner, packageID); ghPkg != nil {
				if ghPkg.Repository.HTMLURL != "" {
					pkg.ProjectURL = ghPkg.Repository.HTMLURL
				} else {
					pkg.ProjectURL = "https://github.com/" + owner
				}
			}
		}
	}
	if meta.Deprecation != nil {
		pkg.Deprecated = true
		pkg.DeprecationMessage = meta.Deprecation.Message
		pkg.AlternatePackageID = meta.Deprecation.AlternatePackage.ID
	}

	logging.Debug("[%s] SearchExact %q completed in %s (%d versions)", s.sourceName, packageID, time.Since(searchStart), len(versions))
	if kept != "" {
		memo.Keep(kept, pkg.clone())
	}
	return pkg, nil
}

// clone is a copy of p that shares nothing a caller may change with it.
func (p *PackageInfo) clone() *PackageInfo {
	c := *p
	c.Authors, c.Tags = cloneSet(p.Authors), cloneSet(p.Tags)
	if p.Versions != nil {
		c.Versions = make([]PackageVersion, len(p.Versions))
	}
	for i, v := range p.Versions {
		v.Frameworks = exactCopy(v.Frameworks)
		v.Vulnerabilities = exactCopy(v.Vulnerabilities)
		if v.DependencyGroups != nil {
			groups := make([]DependencyGroup, len(v.DependencyGroups))
			for j, g := range v.DependencyGroups {
				g.Dependencies = exactCopy(g.Dependencies)
				groups[j] = g
			}
			v.DependencyGroups = groups
		}
		if v.Deprecation != nil {
			d := *v.Deprecation
			d.Reasons = exactCopy(d.Reasons)
			v.Deprecation = &d
		}
		c.Versions[i] = v
	}
	return &c
}

// exactCopy is a copy of s with no spare capacity, so an append to it never
// writes where another copy's elements are; nil stays nil.
func exactCopy[T any](s []T) []T {
	if s == nil {
		return nil
	}
	out := make([]T, len(s))
	copy(out, s)
	return out
}

func cloneSet[T comparable](s set.Set[T]) set.Set[T] {
	if s == nil {
		return nil
	}
	out := make(set.Set[T], len(s))
	for v := range s {
		out.Add(v)
	}
	return out
}

// maxPageFetches bounds the registration pages of one package fetched at
// once.
const maxPageFetches = 8

// fetchRegistrationPages fills in the items of each page the index did not
// inline, fetching the pages in parallel as NuGet's RegistrationUtility
// does. A failure is the first failing page's in index order, as a fetch
// of one page after another would report.
func (s *NugetService) fetchRegistrationPages(ctx context.Context, pages []registrationPage) error {
	var wanted []int
	for pi := range pages {
		if len(pages[pi].Items) == 0 {
			wanted = append(wanted, pi)
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	errs := make([]error, len(pages))
	fetchPage := func(pi int) {
		page := &pages[pi]
		logging.Trace("[%s] fetching registration page %d/%d: %s", s.sourceName, pi+1, len(pages), page.ID)
		var fullPage registrationPage
		if err := s.getJSONContext(ctx, page.ID, &fullPage); err != nil {
			errs[pi] = fmt.Errorf("fetching page %s: %w", page.ID, err)
			return
		}
		page.Items = fullPage.Items
	}
	if len(wanted) == 1 {
		fetchPage(wanted[0])
	} else {
		var wg sync.WaitGroup
		slots := make(chan struct{}, maxPageFetches)
		for _, pi := range wanted {
			wg.Add(1)
			slots <- struct{}{}
			go func() {
				defer func() { <-slots; wg.Done() }()
				fetchPage(pi)
			}()
		}
		wg.Wait()
	}
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// VersionsSince returns all versions newer than the given semver string.
func (p *PackageInfo) VersionsSince(since string) []PackageVersion {
	floor := nugetversion.ParseSemVer(since)
	var result []PackageVersion
	for _, v := range p.Versions {
		if v.SemVer.IsNewerThan(floor) {
			result = append(result, v)
		}
	}
	return result
}

type StringOrArray []string

func (s *StringOrArray) UnmarshalJSON(b []byte) error {
	var str string
	if err := json.Unmarshal(b, &str); err == nil {
		*s = []string{str}
		return nil
	}
	var arr []string
	if err := json.Unmarshal(b, &arr); err != nil {
		return err
	}
	*s = arr
	return nil
}

// errXMLResponse reports an XML answer where JSON was expected, which is
// how a NuGet V2 feed answers at its root.
var errXMLResponse = errors.New("the response is XML, not JSON")

// errNuGetV2Feed explains a source that answers like a NuGet V2 feed.
var errNuGetV2Feed = errors.New("this looks like a NuGet V2 feed, which Guget does not support; use the source's NuGet V3 service index (a URL ending in index.json)")

// errNotServiceIndex reports a source URL whose answer is not a NuGet V3
// service index, such as an HTML page or another JSON document.
var errNotServiceIndex = errors.New("not a NuGet V3 service index")

// httpStatusError is returned by getJSONContext for non-200 responses so callers can
// inspect the status code and decide whether to treat it as a hard failure.
type httpStatusError struct {
	Code int
	URL  string
	// Credentials says, for a 401 or 403, whether the request carried
	// credentials: credentialsSent or credentialsNone; empty otherwise.
	Credentials string
}

const (
	credentialsSent = "credentials refused"
	credentialsNone = "the source wants credentials, and none are set up for it"
)

func (e *httpStatusError) Error() string {
	text := fmt.Sprintf("HTTP %d %s for %s", e.Code, http.StatusText(e.Code), e.URL)
	if e.Credentials != "" {
		text += " (" + e.Credentials + ")"
	}
	return text
}

// sentCredentials says, for a 401 or 403 answer, whether the source got
// credentials: from NuGet.Config, or from a credential provider.
func (s *NugetService) sentCredentials(status int) string {
	if !isAuthChallenge(status) {
		return ""
	}
	at, _ := s.client.Transport.(*authTransport)
	if at == nil {
		return ""
	}
	at.mu.Lock()
	defer at.mu.Unlock()
	if at.password == "" && (at.username == "" || at.username == "nobody") {
		return credentialsNone
	}
	return credentialsSent
}

// isTransientHTTP returns true for HTTP status codes that are worth retrying.
func isTransientHTTP(code int) bool {
	switch code {
	case http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	}
	return false
}

func (s *NugetService) getJSONContext(ctx context.Context, u string, dst any) error {
	logging.Trace("[%s] GET %s", s.sourceName, u)
	run := runOf(ctx)
	run.begin(s.sourceName)
	defer run.end(ctx, s.sourceName)
	release, err := s.slot(ctx)
	if err != nil {
		return err
	}
	defer release()
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := s.client.Do(req)
	elapsed := time.Since(start)
	if err != nil {
		logging.Trace("[%s] GET %s failed after %s: %v", s.sourceName, u, elapsed, err)
		return err
	}
	// Retry once on transient HTTP errors, after the wait a 429 or 503
	// asks for. The slot is kept, so a throttling source is asked less.
	if isTransientHTTP(resp.StatusCode) {
		resp.Body.Close()
		wait, asked := retryAfter(resp)
		if !asked {
			wait = time.Duration(500+rand.Intn(1000)) * time.Millisecond
		}
		logging.Warn("[%s] GET %s → %d, retrying in %dms...", s.sourceName, u, resp.StatusCode, wait.Milliseconds())
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		resp, err = s.client.Do(req)
		if err != nil {
			logging.Warn("[%s] GET %s retry failed: %v", s.sourceName, u, err)
			return err
		}
	}
	defer resp.Body.Close()
	logging.Trace("[%s] GET %s → %d (%s)", s.sourceName, u, resp.StatusCode, time.Since(start))
	if resp.StatusCode != http.StatusOK {
		return &httpStatusError{Code: resp.StatusCode, URL: u, Credentials: s.sentCredentials(resp.StatusCode)}
	}
	decStart := time.Now()
	body := bufio.NewReader(resp.Body)
	if first, _ := firstNonSpace(body); first == '<' {
		return errXMLResponse
	}
	err = json.NewDecoder(body).Decode(dst)
	logging.Trace("[%s] JSON decode %s (%s)", s.sourceName, u, time.Since(decStart))
	return err
}

// firstNonSpace peeks past leading whitespace and a UTF-8 byte order mark
// and returns the first other byte without consuming it.
func firstNonSpace(r *bufio.Reader) (byte, error) {
	for {
		peek, err := r.Peek(1)
		if err != nil {
			return 0, err
		}
		switch peek[0] {
		case ' ', '\t', '\r', '\n':
			_, _ = r.ReadByte()
		case 0xEF:
			if bom, _ := r.Peek(3); bytes.Equal(bom, []byte{0xEF, 0xBB, 0xBF}) {
				_, _ = r.Discard(3)
				continue
			}
			return peek[0], nil
		default:
			return peek[0], nil
		}
	}
}

// resourceTypeVersion parses the version suffix from a NuGet service index resource type,
// e.g. "SearchQueryService/3.0.0-beta" → SemVer{3,0,0,"beta"}.
// Unversioned types (e.g. "SearchQueryService") return a zero SemVer.
func resourceTypeVersion(resourceType string) nugetversion.SemVer {
	if idx := strings.IndexByte(resourceType, '/'); idx >= 0 {
		return nugetversion.ParseSemVer(resourceType[idx+1:])
	}
	return nugetversion.SemVer{}
}

func SortVersionsDesc(vs []PackageVersion) {
	slices.SortStableFunc(vs, func(a, b PackageVersion) int { return b.SemVer.Compare(a.SemVer) })
}

// fetchNuspecErrContext reads a version's .nuspec from the flat container
// at flatBase, saying why it read nothing. A source that does not have the
// version (HTTP 404) is not an error.
func (s *NugetService) fetchNuspecErrContext(ctx context.Context, flatBase, packageID, version string) (string, error) {
	lower := strings.ToLower(packageID)
	u := fmt.Sprintf("%s/%s/%s/%s.nuspec", flatBase, lower, version, lower)
	logging.Trace("fetchNuspec: GET %s", u)
	release, err := s.slot(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		logging.Trace("fetchNuspec: %s/%s returned HTTP %d", packageID, version, resp.StatusCode)
		return "", nil
	}
	if resp.StatusCode != http.StatusOK {
		logging.Trace("fetchNuspec: %s/%s returned HTTP %d", packageID, version, resp.StatusCode)
		return "", fmt.Errorf("%s returned HTTP %d for the .nuspec of %s %s", s.sourceName, resp.StatusCode, packageID, version)
	}
	const maxNuspecSize = 4 * 1024 * 1024
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxNuspecSize+1))
	if err != nil {
		logging.Debug("fetchNuspec: could not read complete manifest for %s/%s", packageID, version)
		return "", err
	}
	if len(body) > maxNuspecSize {
		logging.Debug("fetchNuspec: could not read complete manifest for %s/%s", packageID, version)
		return "", fmt.Errorf("the .nuspec of %s %s from %s is larger than %d bytes", packageID, version, s.sourceName, maxNuspecSize)
	}
	return string(body), nil
}

// extractRepoURL extracts the <repository url="..."> attribute from nuspec XML.
func extractRepoURL(body string) string {
	idx := strings.Index(body, "<repository ")
	if idx < 0 {
		return ""
	}
	tag := body[idx:]
	end := strings.Index(tag, "/>")
	if end < 0 {
		end = strings.Index(tag, ">")
	}
	if end < 0 {
		return ""
	}
	tag = tag[:end]
	const urlAttr = `url="`
	ui := strings.Index(tag, urlAttr)
	if ui < 0 {
		return ""
	}
	urlStart := ui + len(urlAttr)
	urlEnd := strings.Index(tag[urlStart:], `"`)
	if urlEnd < 0 {
		return ""
	}
	return tag[urlStart : urlStart+urlEnd]
}

// FetchNuspec fetches the .nuspec XML body for a package version.
// Returns "" if the flat container is unavailable or the fetch fails.
func (s *NugetService) FetchNuspec(packageID, version string) string {
	return s.FetchNuspecContext(context.Background(), packageID, version)
}

func (s *NugetService) FetchNuspecContext(ctx context.Context, packageID, version string) string {
	body, _ := s.FetchNuspecErrContext(ctx, packageID, version)
	return body
}

// FetchNuspecErrContext is FetchNuspecContext saying why it read nothing:
// the service index could not be read, the request failed or timed out, or
// the source answered with an error. A source without package content
// (PackageBaseAddress) or without the version reads nothing and is not an
// error.
func (s *NugetService) FetchNuspecErrContext(ctx context.Context, packageID, version string) (string, error) {
	if s.deferred != nil {
		ready, err := s.deferred.resolve(ctx)
		if err != nil {
			return "", err
		}
		return ready.FetchNuspecErrContext(ctx, packageID, version)
	}
	if s.flatBase == "" {
		logging.Trace("FetchNuspec: [%s] no PackageBaseAddress available", s.sourceName)
		return "", nil
	}
	return s.fetchNuspecErrContext(ctx, s.flatBase, packageID, version)
}

// ExtractNuspecRepoURL extracts <repository url="..."> from nuspec XML.
func ExtractNuspecRepoURL(body string) string {
	repoURL := extractRepoURL(body)
	return repoURL
}

// ExtractNuspecReleaseNotes extracts inline <releaseNotes> from nuspec XML.
func ExtractNuspecReleaseNotes(body string) string {
	const openTag = "<releaseNotes>"
	const closeTag = "</releaseNotes>"
	start := strings.Index(body, openTag)
	if start < 0 {
		return ""
	}
	start += len(openTag)
	end := strings.Index(body[start:], closeTag)
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(body[start : start+end])
}
