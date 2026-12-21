// Package releasenotes reads a package's release notes from its source
// repository's GitHub releases.
package releasenotes

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/timing"
)

// GitHubRelease represents a single release from the GitHub Releases API.
type GitHubRelease struct {
	TagName     string `json:"tag_name"`
	Name        string `json:"name"`
	Body        string `json:"body"`
	PublishedAt string `json:"published_at"`
	HTMLURL     string `json:"html_url"`
}

// ParseGitHubRepo extracts owner and repo from a GitHub URL.
// Returns ("","") if the URL is not a recognised GitHub repository URL.
func ParseGitHubRepo(rawURL string) (owner, repo string) {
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
var githubClient = &http.Client{Transport: timing.Transport(nil), Timeout: 15 * time.Second}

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
