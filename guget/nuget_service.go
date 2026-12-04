package main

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
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/set"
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
}

// PackageVersion is an enriched version with semver + framework info.
type PackageVersion struct {
	SemVer            SemVer
	NugetOrgPublished time.Time              // public feed date, retained separately from the selected source
	Published         time.Time              // when this version was published
	Frameworks        []TargetFramework      // target frameworks this version supports
	Vulnerabilities   []PackageVulnerability // CVE advisories for this specific version
	DependencyGroups  []dependencyGroup      // declared dependencies, for dep tree overlay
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
	DependencyGroups []dependencyGroup      `json:"dependencyGroups"`
	Vulnerabilities  []PackageVulnerability `json:"vulnerabilities"`
	Deprecation      *deprecationRaw        `json:"deprecation"`
}

type repositoryMeta struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

type dependencyGroup struct {
	TargetFramework string              `json:"targetFramework"` // e.g. ".NETStandard2.0", "net6.0"
	Dependencies    []packageDependency `json:"dependencies"`
}

type packageDependency struct {
	ID    string `json:"id"`
	Range string `json:"range"`
}

// PackageVulnerability holds CVE advisory info for a specific package version.
type PackageVulnerability struct {
	AdvisoryURL string      `json:"advisoryUrl"`
	Severity    IntOrString `json:"severity"` // 0=low 1=moderate 2=high 3=critical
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

// errPackageNotFound reports that a source has no version of a package. It
// is an answer, not a source failure.
var errPackageNotFound = errors.New("not found")

// authTransport injects Basic Auth and, like NuGet restore, asks credential
// providers when a feed answers 401 or 403.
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

func newAuthTransport(source NugetSource) *authTransport {
	username := source.Username
	// GitHub Packages serves public packages to Basic Auth user "nobody"
	// with an empty password, but rejects anonymous requests.
	if username == "" && source.Password == "" && strings.Contains(strings.ToLower(source.URL), "nuget.pkg.github.com") {
		username = "nobody"
	}
	return &authTransport{
		base:       sourceTransport(source.Proxy),
		sourceURL:  source.URL,
		sourceName: source.Name,
		username:   username,
		password:   source.Password,
	}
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
	searchBase     string   // resolved from service index
	regBase        string   // RegistrationsBaseUrl
	flatBase       string   // PackageBaseAddress (flat container for .nupkg/.nuspec)
	detailTemplate string   // PackageDetailsUriTemplate (e.g. "https://.../packages/{id}/{version}")
	adoSearchBase  string   // Azure DevOps REST API base (faster alternative to SearchQueryService)
	adoUpstreams   []string // public NuGet upstream source URLs discovered from ADO feed config

	// upstreamSearchBases caches the resolved SearchQueryService URL for each
	// upstream source index, avoiding re-fetching the service index on every search.
	upstreamSearchBases sync.Map // map[serviceIndexURL]string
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
			key := strings.ToLower(strings.TrimRight(u, "/"))
			if configuredURLs[key] {
				logging.Debug("[%s] skipping upstream %s (already a configured source)", svc.sourceName, u)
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

type ghPackageResponse struct {
	Repository struct {
		FullName string `json:"full_name"`
		HTMLURL  string `json:"html_url"`
	} `json:"repository"`
}

// fetchGitHubPackage calls the GitHub API to get package metadata including
// the linked repository. Returns nil on any error (best-effort).
func (s *NugetService) fetchGitHubPackage(owner, packageName string) *ghPackageResponse {
	return s.fetchGitHubPackageContext(context.Background(), owner, packageName)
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
func NewNugetService(source NugetSource) (*NugetService, error) {
	return NewNugetServiceContext(context.Background(), source)
}

func NewNugetServiceContext(ctx context.Context, source NugetSource) (*NugetService, error) {
	if !strings.HasPrefix(strings.ToLower(source.URL), "http://") && !strings.HasPrefix(strings.ToLower(source.URL), "https://") {
		return nil, fmt.Errorf("source is restore-only; metadata browsing requires an HTTP(S) NuGet V3 service index")
	}
	svc := &NugetService{
		sourceURL:  source.URL,
		sourceName: source.Name,
		client:     newSourceHTTPClient(source, 15*time.Second),
	}
	if err := svc.resolveEndpointsContext(ctx); err != nil {
		return nil, err
	}
	return svc, nil
}

func (s *NugetService) resolveEndpoints() error {
	return s.resolveEndpointsContext(context.Background())
}

func (s *NugetService) resolveEndpointsContext(ctx context.Context) error {
	var idx serviceIndex
	if err := s.getJSONContext(ctx, s.sourceURL, &idx); err != nil {
		if errors.Is(err, errXMLResponse) {
			return errNuGetV2Feed
		}
		return fmt.Errorf("fetching service index: %w", err)
	}
	var searchVer, regVer SemVer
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
		return fmt.Errorf("RegistrationsBaseUrl not found in service index")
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
					s.adoUpstreams = append(s.adoUpstreams, us.Location)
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
	if s.deferred != nil {
		ready, err := s.deferred.resolve(ctx)
		if err != nil {
			return nil, err
		}
		return ready.SearchOptionsContext(ctx, query, take, prerelease)
	}
	if s.adoSearchBase != "" {
		return s.searchADOContext(ctx, query, take, prerelease)
	}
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

// searchADO uses the Azure DevOps REST API for package search, which is
// dramatically faster than the NuGet SearchQueryService on ADO feeds.
// When the feed has public NuGet upstream sources (e.g. nuget.org), those
// are searched directly in parallel so the user sees the full package
// catalogue without the 25-30 s penalty of the query2 fan-out.
func (s *NugetService) searchADO(query string, take int) ([]SearchResult, error) {
	return s.searchADOContext(context.Background(), query, take, false)
}

func (s *NugetService) searchADOContext(ctx context.Context, query string, take int, prerelease bool) ([]SearchResult, error) {
	logging.Debug("[%s] ADO REST API search query=%q take=%d upstreams=%d", s.sourceName, query, take, len(s.adoUpstreams))

	type searchResult struct {
		results []SearchResult
		err     error
		source  string
	}

	workers := 1 + len(s.adoUpstreams)
	ch := make(chan searchResult, workers)

	// 1. Search the ADO feed itself (cached/local packages).
	go func() {
		results, err := s.searchADOLocalContext(ctx, query, take)
		ch <- searchResult{results, err, "ado"}
	}()

	// 2. Search each public upstream source directly.
	for _, upstream := range s.adoUpstreams {
		go func(loc string) {
			results, err := s.searchUpstreamContext(ctx, loc, query, take, prerelease)
			ch <- searchResult{results, err, loc}
		}(upstream)
	}

	// Merge results, dedup by lowercase package ID.
	seen := make(map[string]bool)
	var merged []SearchResult
	var lastErr error
	for range workers {
		var sr searchResult
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case sr = <-ch:
		}
		if sr.err != nil {
			logging.Warn("[%s] search source %s failed: %v", s.sourceName, sr.source, sr.err)
			lastErr = sr.err
			continue
		}
		for _, r := range sr.results {
			key := strings.ToLower(r.ID)
			if seen[key] {
				continue
			}
			seen[key] = true
			merged = append(merged, r)
		}
	}

	if len(merged) == 0 && lastErr != nil {
		return nil, lastErr
	}
	logging.Debug("[%s] ADO search returned %d merged results", s.sourceName, len(merged))
	return merged, nil
}

// searchADOLocal searches the ADO REST API for packages cached in the feed.
func (s *NugetService) searchADOLocal(query string, take int) ([]SearchResult, error) {
	return s.searchADOLocalContext(context.Background(), query, take)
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

// searchUpstream searches a public upstream NuGet source directly.
// The SearchQueryService URL for each upstream is resolved once and cached
// on the NugetService so subsequent searches skip the service index fetch.
func (s *NugetService) searchUpstream(serviceIndexURL, query string, take int) ([]SearchResult, error) {
	return s.searchUpstreamContext(context.Background(), serviceIndexURL, query, take, false)
}

func (s *NugetService) searchUpstreamContext(ctx context.Context, serviceIndexURL, query string, take int, prerelease bool) ([]SearchResult, error) {
	logging.Debug("[upstream] searching %s for %q", serviceIndexURL, query)

	searchBase, err := s.resolveUpstreamSearchBaseContext(ctx, serviceIndexURL)
	if err != nil {
		return nil, err
	}

	// Search the upstream.
	params := url.Values{}
	params.Set("q", query)
	params.Set("take", strconv.Itoa(take))
	params.Set("prerelease", strconv.FormatBool(prerelease))
	params.Set("semVerLevel", "2.0.0")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, searchBase+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &httpStatusError{Code: resp.StatusCode, URL: searchBase}
	}
	var searchResp searchResponse
	if err := json.NewDecoder(resp.Body).Decode(&searchResp); err != nil {
		return nil, fmt.Errorf("decoding search response: %w", err)
	}
	logging.Debug("[upstream] %s returned %d results", serviceIndexURL, len(searchResp.Data))
	return searchResp.Data, nil
}

// resolveUpstreamSearchBase returns the cached SearchQueryService URL for the
// given upstream service index, fetching and caching it on first call.
func (s *NugetService) resolveUpstreamSearchBase(serviceIndexURL string) (string, error) {
	return s.resolveUpstreamSearchBaseContext(context.Background(), serviceIndexURL)
}

func (s *NugetService) resolveUpstreamSearchBaseContext(ctx context.Context, serviceIndexURL string) (string, error) {
	if v, ok := s.upstreamSearchBases.Load(serviceIndexURL); ok {
		return v.(string), nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, serviceIndexURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", &httpStatusError{Code: resp.StatusCode, URL: serviceIndexURL}
	}
	var idx serviceIndex
	if err := json.NewDecoder(resp.Body).Decode(&idx); err != nil {
		return "", fmt.Errorf("decoding service index: %w", err)
	}

	var searchBase string
	var searchVer SemVer
	for _, r := range idx.Resources {
		if strings.HasPrefix(r.Type, "SearchQueryService") {
			if v := resourceTypeVersion(r.Type); searchBase == "" || v.IsNewerThan(searchVer) {
				searchBase = r.ID
				searchVer = v
			}
		}
	}
	if searchBase == "" {
		return "", fmt.Errorf("SearchQueryService not found in %s", serviceIndexURL)
	}

	s.upstreamSearchBases.Store(serviceIndexURL, searchBase)
	logging.Debug("[upstream] cached search base for %s → %s", serviceIndexURL, searchBase)
	return searchBase, nil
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

	var regIdx registrationIndex
	if err := s.getJSONContext(ctx, regURL, &regIdx); err != nil {
		var he *httpStatusError
		if errors.As(err, &he) && he.Code == http.StatusNotFound {
			logging.Debug("[%s] %q not found (404)", s.sourceName, packageID)
			return nil, fmt.Errorf("package %q %w", packageID, errPackageNotFound)
		}
		return nil, err
	}

	logging.Trace("[%s] registration index for %q has %d page(s)", s.sourceName, packageID, len(regIdx.Items))

	var versions []PackageVersion
	// Metadata comes from the newest listed stable version, falling back to
	// the newest listed, newest stable, then newest version.
	var latestLeaf, latestStableLeaf, latestListedLeaf, latestListedStableLeaf *registrationLeaf
	newer := func(current *registrationLeaf, v SemVer) bool {
		return current == nil || v.IsNewerThan(ParseSemVer(current.Version))
	}

	for pi, page := range regIdx.Items {
		items := page.Items
		if len(items) == 0 {
			// Page not inlined — fetch it separately.
			logging.Trace("[%s] fetching registration page %d/%d: %s", s.sourceName, pi+1, len(regIdx.Items), page.ID)
			var fullPage registrationPage
			if err := s.getJSONContext(ctx, page.ID, &fullPage); err != nil {
				return nil, fmt.Errorf("fetching page %s: %w", page.ID, err)
			}
			items = fullPage.Items
		}

		for i := range items {
			ce := &items[i].CatalogEntry
			sv := ParseSemVer(ce.Version)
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
			seen := set.New[frameworkKey]()
			var frameworks []TargetFramework
			for _, dg := range ce.DependencyGroups {
				framework := parsePackageFramework(dg.TargetFramework)
				if !seen.Contains(framework.key()) {
					seen.Add(framework.key())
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
		return nil, fmt.Errorf("package %q %w", packageID, errPackageNotFound)
	}

	sortVersionsDesc(versions)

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
	return pkg, nil
}

// VersionsSince returns all versions newer than the given semver string.
func (p *PackageInfo) VersionsSince(since string) []PackageVersion {
	floor := ParseSemVer(since)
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

// httpStatusError is returned by getJSON for non-200 responses so callers can
// inspect the status code and decide whether to treat it as a hard failure.
type httpStatusError struct {
	Code int
	URL  string
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("HTTP %d for %s", e.Code, e.URL)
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

func (s *NugetService) getJSON(u string, dst any) error {
	return s.getJSONContext(context.Background(), u, dst)
}

func (s *NugetService) getJSONContext(ctx context.Context, u string, dst any) error {
	logging.Trace("[%s] GET %s", s.sourceName, u)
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
	// Retry once on transient HTTP errors.
	if isTransientHTTP(resp.StatusCode) {
		resp.Body.Close()
		jitter := 500 + rand.Intn(1000)
		logging.Warn("[%s] GET %s → %d, retrying in %dms...", s.sourceName, u, resp.StatusCode, jitter)
		timer := time.NewTimer(time.Duration(jitter) * time.Millisecond)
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
		return &httpStatusError{Code: resp.StatusCode, URL: u}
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

// normFramework shortens a registration targetFramework string for display
// (e.g. ".NETFramework4.6.2" → "net462", ".NETStandard2.0" → "netstandard2.0").
// An empty string returns "any". Compatibility parses the original string.
func normFramework(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "any"
	}
	low := strings.ToLower(strings.ReplaceAll(raw, " ", ""))

	// Handle explicit .NET prefixes from the NuGet API
	switch {
	case strings.HasPrefix(low, ".netstandard"):
		return strings.TrimPrefix(low, ".")
	case strings.HasPrefix(low, ".netframework"):
		// .NETFramework4.6.2 → net462
		ver := strings.TrimPrefix(low, ".netframework")
		ver = strings.ReplaceAll(ver, ".", "")
		return "net" + ver
	case strings.HasPrefix(low, ".netcoreapp"):
		return strings.TrimPrefix(low, ".")
	case strings.HasPrefix(low, ".net"):
		return strings.TrimPrefix(low, ".")
	}
	return low
}

// resourceTypeVersion parses the version suffix from a NuGet service index resource type,
// e.g. "SearchQueryService/3.0.0-beta" → SemVer{3,0,0,"beta"}.
// Unversioned types (e.g. "SearchQueryService") return a zero SemVer.
func resourceTypeVersion(resourceType string) SemVer {
	if idx := strings.IndexByte(resourceType, '/'); idx >= 0 {
		return ParseSemVer(resourceType[idx+1:])
	}
	return SemVer{}
}

func sortVersionsDesc(vs []PackageVersion) {
	slices.SortStableFunc(vs, func(a, b PackageVersion) int { return b.SemVer.Compare(a.SemVer) })
}

// --- Release Notes ---

// GitHubRelease represents a single release from the GitHub Releases API.
type GitHubRelease struct {
	TagName     string `json:"tag_name"`
	Name        string `json:"name"`
	Body        string `json:"body"`
	PublishedAt string `json:"published_at"`
	HTMLURL     string `json:"html_url"`
}

// parseGitHubRepo extracts owner and repo from a GitHub URL.
// Returns ("","") if the URL is not a recognised GitHub repository URL.
func parseGitHubRepo(rawURL string) (owner, repo string) {
	u, err := url.Parse(strings.TrimSuffix(rawURL, ".git"))
	if err != nil || !strings.EqualFold(u.Host, "github.com") {
		return "", ""
	}
	parts := strings.SplitN(strings.TrimPrefix(u.Path, "/"), "/", 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", ""
	}
	return parts[0], parts[1]
}

// githubClient is a shared HTTP client for GitHub API calls with a timeout.
var githubClient = &http.Client{Timeout: 15 * time.Second}

// FetchGitHubReleases returns up to `limit` releases for the given GitHub repo.
func FetchGitHubReleases(owner, repo string, limit int) ([]GitHubRelease, error) {
	return FetchGitHubReleasesContext(context.Background(), owner, repo, limit)
}

func FetchGitHubReleasesContext(ctx context.Context, owner, repo string, limit int) ([]GitHubRelease, error) {
	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/releases?per_page=%d", owner, repo, limit)
	logging.Trace("FetchGitHubReleases: GET %s", apiURL)
	req, err := http.NewRequestWithContext(ctx, "GET", apiURL, nil)
	if err != nil {
		logging.Trace("FetchGitHubReleases: request error: %v", err)
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	resp, err := githubClient.Do(req)
	if err != nil {
		logging.Trace("FetchGitHubReleases: fetch error: %v", err)
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		logging.Trace("FetchGitHubReleases: %s/%s returned HTTP %d", owner, repo, resp.StatusCode)
		return nil, fmt.Errorf("GitHub API returned %d", resp.StatusCode)
	}
	var releases []GitHubRelease
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		logging.Trace("FetchGitHubReleases: decode error: %v", err)
		return nil, err
	}
	logging.Trace("FetchGitHubReleases: %s/%s returned %d release(s)", owner, repo, len(releases))
	return releases, nil
}

// FetchGitHubReleaseByTag returns the release for a specific tag.
// Tries the exact version string first, then with a "v" prefix.
func FetchGitHubReleaseByTag(owner, repo, version string) (*GitHubRelease, error) {
	logging.Trace("FetchGitHubReleaseByTag: %s/%s tag=%s", owner, repo, version)
	for _, tag := range []string{version, "v" + version} {
		apiURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/releases/tags/%s", owner, repo, tag)
		logging.Trace("FetchGitHubReleaseByTag: trying GET %s", apiURL)
		req, err := http.NewRequest("GET", apiURL, nil)
		if err != nil {
			continue
		}
		req.Header.Set("Accept", "application/vnd.github.v3+json")
		resp, err := githubClient.Do(req)
		if err != nil {
			logging.Trace("FetchGitHubReleaseByTag: fetch error for tag %s: %v", tag, err)
			continue
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			logging.Trace("FetchGitHubReleaseByTag: tag %s returned HTTP %d", tag, resp.StatusCode)
			continue
		}
		var rel GitHubRelease
		if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
			logging.Trace("FetchGitHubReleaseByTag: decode error for tag %s: %v", tag, err)
			continue
		}
		logging.Trace("FetchGitHubReleaseByTag: found release %q for tag %s", rel.Name, tag)
		return &rel, nil
	}
	logging.Trace("FetchGitHubReleaseByTag: no release found for %s/%s tag %s", owner, repo, version)
	return nil, fmt.Errorf("no release found for %s/%s tag %s", owner, repo, version)
}

// fetchNuspec fetches the .nuspec from the given flat container base URL
// using the service's authenticated HTTP client.
func (s *NugetService) fetchNuspec(flatBase, packageID, version string) string {
	return s.fetchNuspecContext(context.Background(), flatBase, packageID, version)
}

func (s *NugetService) fetchNuspecContext(ctx context.Context, flatBase, packageID, version string) string {
	lower := strings.ToLower(packageID)
	u := fmt.Sprintf("%s/%s/%s/%s.nuspec", flatBase, lower, version, lower)
	logging.Trace("fetchNuspec: GET %s", u)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return ""
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		logging.Trace("fetchNuspec: %s/%s returned HTTP %d", packageID, version, resp.StatusCode)
		return ""
	}
	const maxNuspecSize = 4 * 1024 * 1024
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxNuspecSize+1))
	if err != nil || len(body) > maxNuspecSize {
		logging.Debug("fetchNuspec: could not read complete manifest for %s/%s", packageID, version)
		return ""
	}
	return string(body)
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
	if s.deferred != nil {
		ready, err := s.deferred.resolve(ctx)
		if err != nil {
			return ""
		}
		return ready.FetchNuspecContext(ctx, packageID, version)
	}
	if s.flatBase == "" {
		logging.Trace("FetchNuspec: [%s] no PackageBaseAddress available", s.sourceName)
		return ""
	}
	return s.fetchNuspecContext(ctx, s.flatBase, packageID, version)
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
