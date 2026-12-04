package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/msbuildstatic"
)

// NuGet audit, as restore runs it
// (https://learn.microsoft.com/nuget/concepts/auditing-packages):
// vulnerability data comes from the VulnerabilityInfo resource of the audit
// sources, or of the package sources when NuGet.Config sets none, and each
// project's NuGetAudit, NuGetAuditLevel, and NuGetAuditSuppress decide what
// is reported. Guget also keeps the vulnerabilities registration leaves
// carry, which dotnet list package --vulnerable reports.
//
// Privacy: the VulnerabilityInfo download is a bulk download of every known
// vulnerability (the service index, the vulnerability index, and its
// pages). Its requests carry no package name, so it is safe to make to every
// audit or package source whatever package source mapping says; packages are
// looked up in the downloaded data locally. NuGet applies every source's
// vulnerability data to every package in the same way
// (AuditUtility.FindPackagesWithKnownVulnerabilities).

// projectAudit is a project's NuGet audit configuration.
type projectAudit struct {
	Disabled bool // NuGetAudit is false
	// MinSeverity is NuGetAuditLevel: 0 low (the default), 1 moderate,
	// 2 high, 3 critical.
	MinSeverity int
	// Suppressed are the NuGetAuditSuppress advisory URLs. NuGet matches
	// them exactly (AuditUtility keys a Dictionary<string, bool> with the
	// default ordinal comparer by Url.OriginalString).
	Suppressed []string
}

// auditSettings reads a project's audit configuration from its static
// evaluation. A value static evaluation cannot decide, or an invalid one,
// leaves NuGet's default (audit on, level low), and a suppression it cannot
// decide is not applied, so guget never hides an advisory restore reports.
// Values follow NuGet RestoreAuditProperties.TryParseEnableAudit and
// TryParseAuditLevel.
func auditSettings(projectPath string, evaluation *msbuildstatic.Evaluation) projectAudit {
	var audit projectAudit
	if text, known, set := evaluation.Property("NuGetAudit"); known && set {
		switch value := strings.TrimSpace(text); {
		case value == "", strings.EqualFold(value, "true"), strings.EqualFold(value, "enable"), strings.EqualFold(value, "default"):
		case strings.EqualFold(value, "false"), strings.EqualFold(value, "disable"):
			audit.Disabled = true
		default:
			logging.Warn("%s: NuGetAudit %q is not true or false; auditing as NuGet does (NU1014)", projectPath, value)
		}
	}
	if text, known, set := evaluation.Property("NuGetAuditLevel"); known && set && strings.TrimSpace(text) != "" {
		level := strings.TrimSpace(text)
		switch {
		case strings.EqualFold(level, "low"):
		case strings.EqualFold(level, "moderate"):
			audit.MinSeverity = 1
		case strings.EqualFold(level, "high"):
			audit.MinSeverity = 2
		case strings.EqualFold(level, "critical"):
			audit.MinSeverity = 3
		default:
			logging.Warn("%s: NuGetAuditLevel %q is not low, moderate, high, or critical; using low as NuGet does (NU1014)", projectPath, level)
		}
	}
	for _, suppression := range evaluation.AuditSuppressions {
		if suppression.Conditional {
			logging.Debug("%s: NuGetAuditSuppress %s depends on a condition static evaluation cannot decide; not applied", projectPath, suppression.URL)
			continue
		}
		if !slices.Contains(audit.Suppressed, suppression.URL) {
			audit.Suppressed = append(audit.Suppressed, suppression.URL)
		}
	}
	return audit
}

// reports says whether restore reports the advisory for this project. As in
// NuGet, an advisory of unknown severity passes the level.
func (a projectAudit) reports(advisory PackageVulnerability) bool {
	if a.Disabled {
		return false
	}
	if severity := int(advisory.Severity); severity >= 0 && severity <= 3 && severity < a.MinSeverity {
		return false
	}
	return !slices.Contains(a.Suppressed, advisory.AdvisoryURL)
}

// auditReports says whether restore reports the advisory for any of the
// projects. Without projects nothing is known to hide it.
func auditReports(projects []*ParsedProject, advisory PackageVulnerability) bool {
	if len(projects) == 0 {
		return true
	}
	for _, project := range projects {
		if project == nil || project.Audit.reports(advisory) {
			return true
		}
	}
	return false
}

// reportedAdvisories keeps the advisories restore reports for any of the
// projects.
func reportedAdvisories(advisories []InstalledAdvisory, projects []*ParsedProject) []InstalledAdvisory {
	var kept []InstalledAdvisory
	for _, advisory := range advisories {
		if auditReports(projects, advisory.PackageVulnerability) {
			kept = append(kept, advisory)
		}
	}
	return kept
}

// reportedVulnerabilities keeps the vulnerabilities restore reports for any
// of the projects.
func reportedVulnerabilities(vulnerabilities []PackageVulnerability, projects []*ParsedProject) []PackageVulnerability {
	var kept []PackageVulnerability
	for _, vulnerability := range vulnerabilities {
		if auditReports(projects, vulnerability) {
			kept = append(kept, vulnerability)
		}
	}
	return kept
}

// vulnerabilitySource is a source whose VulnerabilityInfo a scope uses.
type vulnerabilitySource struct {
	Source NugetSource
	// Audit is set for an <auditSources> entry, which should provide
	// vulnerability data (NU1905 when it does not). A package source
	// without the resource is skipped silently.
	Audit bool
}

// errNoVulnerabilityData reports an audit source without vulnerability data.
var errNoVulnerabilityData = errors.New("provides no vulnerability data")

// knownVulnerability is one entry of a VulnerabilityInfo page.
type knownVulnerability struct {
	url      string
	severity int
	versions VersionRange
}

// vulnerabilityData is one source's downloaded VulnerabilityInfo.
type vulnerabilityData struct {
	packages map[string][]knownVulnerability // by lower-case package ID
	none     bool                            // the source has no VulnerabilityInfo resource
}

// vulnerabilityFeed caches one source's vulnerability data for the process,
// as NuGet's HTTP cache keeps it for 30 minutes. A failure is retried after
// a minute, so a broken source is not asked again for every package.
type vulnerabilityFeed struct {
	mu      sync.Mutex
	data    *vulnerabilityData
	err     error
	fetched time.Time
	loading chan struct{}
}

const (
	vulnerabilityDataAge  = 30 * time.Minute
	vulnerabilityRetryAge = time.Minute
	maxVulnerabilityPages = 16 // VulnerabilityInfoResourceV3 reads at most 16 pages
)

var vulnerabilityFeeds sync.Map // feed key → *vulnerabilityFeed

func vulnerabilityFeedKey(source NugetSource) string {
	// Hash credentials so the key never holds secrets.
	return fmt.Sprintf("%s\x00%s\x00%x\x00%+v", source.Name, source.URL,
		sha256.Sum256([]byte(source.Username+"\x00"+source.Password+"\x00"+source.Proxy.Password)), source.Proxy.URL+"\x00"+source.Proxy.Bypass)
}

// knownVulnerabilities returns the source's vulnerability data, downloading
// it once for every caller while it is fresh. A canceled download is not
// kept.
func knownVulnerabilities(ctx context.Context, source vulnerabilitySource) (*vulnerabilityData, error) {
	value, _ := vulnerabilityFeeds.LoadOrStore(vulnerabilityFeedKey(source.Source), &vulnerabilityFeed{})
	feed := value.(*vulnerabilityFeed)
	for {
		feed.mu.Lock()
		if feed.loading == nil {
			age := vulnerabilityDataAge
			if feed.err != nil && !errors.Is(feed.err, errNoVulnerabilityData) {
				age = vulnerabilityRetryAge
			}
			if !feed.fetched.IsZero() && time.Since(feed.fetched) < age {
				data, err := feed.data, feed.err
				feed.mu.Unlock()
				return data, err
			}
			done := make(chan struct{})
			feed.loading = done
			feed.mu.Unlock()
			data, err := fetchVulnerabilityData(ctx, source)
			feed.mu.Lock()
			feed.loading = nil
			if err == nil || ctx.Err() == nil {
				feed.data, feed.err, feed.fetched = data, err, time.Now()
			}
			feed.mu.Unlock()
			close(done)
			return data, err
		}
		done := feed.loading
		feed.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-done:
		}
	}
}

type vulnerabilityIndexEntry struct {
	Name string `json:"@name"`
	ID   string `json:"@id"`
}

type vulnerabilityPageEntry struct {
	URL      string      `json:"url"`
	Severity IntOrString `json:"severity"`
	Versions string      `json:"versions"`
}

// fetchVulnerabilityData downloads a source's VulnerabilityInfo: the service
// index, the vulnerability index, and every page it lists, merged
// additively (https://learn.microsoft.com/nuget/api/vulnerability-info).
func fetchVulnerabilityData(ctx context.Context, vs vulnerabilitySource) (*vulnerabilityData, error) {
	source := vs.Source
	if !source.IsHTTP() {
		if vs.Audit {
			logging.Warn("Audit source [%s] %v (NU1905)", source.Name, errNoVulnerabilityData)
			return nil, errNoVulnerabilityData
		}
		return &vulnerabilityData{none: true}, nil
	}
	client := &NugetService{sourceURL: source.URL, sourceName: source.Name, client: newSourceHTTPClient(source, 30*time.Second)}
	var index serviceIndex
	if err := client.getJSONContext(ctx, source.URL, &index); err != nil {
		if ctx.Err() == nil {
			logging.Warn("Vulnerability data from source [%s] unavailable: %v (NU1900)", source.Name, err)
		}
		return nil, fmt.Errorf("fetching service index: %w", err)
	}
	var indexURL string
	var indexVersion SemVer
	for _, resource := range index.Resources {
		if strings.HasPrefix(resource.Type, "VulnerabilityInfo") {
			if v := resourceTypeVersion(resource.Type); indexURL == "" || v.IsNewerThan(indexVersion) {
				indexURL, indexVersion = resource.ID, v
			}
		}
	}
	if indexURL == "" {
		if vs.Audit {
			logging.Warn("Audit source [%s] %v (NU1905)", source.Name, errNoVulnerabilityData)
			return nil, errNoVulnerabilityData
		}
		logging.Debug("[%s] no VulnerabilityInfo resource", source.Name)
		return &vulnerabilityData{none: true}, nil
	}
	var pages []vulnerabilityIndexEntry
	if err := client.getJSONContext(ctx, indexURL, &pages); err != nil {
		if ctx.Err() == nil {
			logging.Warn("Vulnerability data from source [%s] unavailable: %v (NU1900)", source.Name, err)
		}
		return nil, fmt.Errorf("fetching vulnerability index: %w", err)
	}
	if len(pages) > maxVulnerabilityPages {
		logging.Warn("Source [%s] lists %d vulnerability pages; reading the first %d as NuGet does", source.Name, len(pages), maxVulnerabilityPages)
		pages = pages[:maxVulnerabilityPages]
	}
	data := &vulnerabilityData{packages: make(map[string][]knownVulnerability)}
	for _, page := range pages {
		var raw json.RawMessage
		if err := client.getJSONContext(ctx, page.ID, &raw); err != nil {
			if ctx.Err() == nil {
				logging.Warn("Vulnerability data from source [%s] unavailable: %v (NU1900)", source.Name, err)
			}
			return nil, fmt.Errorf("fetching vulnerability page %s: %w", page.Name, err)
		}
		// A page without vulnerabilities is an empty array.
		if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && trimmed[0] == '[' {
			continue
		}
		var entries map[string][]vulnerabilityPageEntry
		if err := json.Unmarshal(raw, &entries); err != nil {
			return nil, fmt.Errorf("decoding vulnerability page %s: %w", page.Name, err)
		}
		for id, list := range entries {
			key := strings.ToLower(id) // NuGet reads pages case-insensitively
			for _, entry := range list {
				versions, ok := ParseVersionRange(entry.Versions)
				if !ok || entry.URL == "" {
					logging.Debug("[%s] skipping vulnerability %q of %s with range %q", source.Name, entry.URL, id, entry.Versions)
					continue
				}
				data.packages[key] = append(data.packages[key], knownVulnerability{url: entry.URL, severity: int(entry.Severity), versions: versions})
			}
		}
	}
	logging.Debug("[%s] vulnerability data for %d package(s)", source.Name, len(data.packages))
	return data, nil
}

// withKnownVulnerabilities adds the vulnerabilities the sources' downloaded
// data lists for the package to each matching version, after those its
// registration leaves carry, once per advisory URL. It never changes
// metadata in place, since other scopes may share it. A source whose data
// is unavailable is recorded in AuditFailures.
func withKnownVulnerabilities(ctx context.Context, sources []vulnerabilitySource, metadata packageMetadata) packageMetadata {
	if metadata.Info == nil || len(sources) == 0 {
		return metadata
	}
	id := strings.ToLower(metadata.Info.ID)
	var known []knownVulnerability
	for _, source := range sources {
		data, err := knownVulnerabilities(ctx, source)
		if err != nil {
			if ctx.Err() != nil {
				return metadata
			}
			metadata.AuditFailures = append(metadata.AuditFailures, sourceFailure{Source: source.Source.Name, Err: err})
			continue
		}
		known = append(known, data.packages[id]...)
	}
	if len(known) == 0 {
		return metadata
	}
	info := *metadata.Info
	info.Versions = slices.Clone(info.Versions)
	for i := range info.Versions {
		version := &info.Versions[i]
		var added []PackageVulnerability
		for _, k := range known {
			if !k.versions.Satisfies(version.SemVer) || hasAdvisory(version.Vulnerabilities, k.url) || hasAdvisory(added, k.url) {
				continue
			}
			added = append(added, PackageVulnerability{AdvisoryURL: k.url, Severity: IntOrString(k.severity)})
		}
		if len(added) > 0 {
			version.Vulnerabilities = append(slices.Clone(version.Vulnerabilities), added...)
		}
	}
	metadata.Info = &info
	return metadata
}

func hasAdvisory(vulnerabilities []PackageVulnerability, url string) bool {
	for _, v := range vulnerabilities {
		if v.AdvisoryURL == url {
			return true
		}
	}
	return false
}

// mergeVulnerabilities returns a followed by the entries of b whose advisory
// URL a does not have.
func mergeVulnerabilities(a, b []PackageVulnerability) []PackageVulnerability {
	merged := a
	cloned := false
	for _, v := range b {
		if hasAdvisory(merged, v.AdvisoryURL) {
			continue
		}
		if !cloned {
			merged, cloned = slices.Clone(merged), true
		}
		merged = append(merged, v)
	}
	return merged
}

// newSourceHTTPClient returns the HTTP client for a source: its credentials
// and credential providers, and the NuGet.Config proxy when one is set.
// An interactive sign-in happens inside a request, so with --interactive
// the timeout leaves room for it.
func newSourceHTTPClient(source NugetSource, timeout time.Duration) *http.Client {
	if interactiveCredentials() {
		timeout = max(timeout, interactiveCredentialTimeout+timeout)
	}
	return &http.Client{Transport: newAuthTransport(source), Timeout: timeout}
}
