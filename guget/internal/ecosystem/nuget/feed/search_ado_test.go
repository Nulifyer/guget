package feed

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
)

// azureFeed stands in for Azure DevOps and nuget.org: it answers for their
// hosts in place of http.DefaultTransport.
type azureFeed struct {
	// local are the packages the REST search finds, upstream the ones
	// nuget.org's search does, as "ID version".
	local, upstream []string
	// versions are what the feed's registration lists, by lowercase ID; a
	// "!" marks an unlisted version, and the one version "500" a failure.
	versions map[string][]string
	// hold, when set, keeps the registration from answering until closed.
	hold         chan struct{}
	upstreamDown bool
	// origins are the packages the feed lists with the upstream source ID
	// each came from, "" for one published to the feed.
	origins map[string]string
	// public are the versions nuget.org's registration lists, each
	// published an hour after the one before, by lowercase ID.
	public map[string][]string

	mu   sync.Mutex
	seen []*http.Request
}

func (f *azureFeed) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.seen = append(f.seen, r)
	f.mu.Unlock()
	answer := func(code int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: code, Status: http.StatusText(code), Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	list := func(items []string, format string) string {
		var out []string
		for _, item := range items {
			id, version, _ := strings.Cut(item, " ")
			out = append(out, fmt.Sprintf(format, id, version))
		}
		return strings.Join(out, ",")
	}
	const registration = "/acme/_packaging/corp/nuget/v3/registrations/"
	switch path := r.URL.Path; r.URL.Host {
	case "pkgs.dev.azure.com":
		if path == "/acme/_packaging/corp/nuget/v3/index.json" {
			return answer(200, `{"version":"3.0.0","resources":[{"@id":"https://pkgs.dev.azure.com`+registration+`","@type":"RegistrationsBaseUrl/3.6.0"}]}`)
		}
		if id, ok := strings.CutPrefix(path, registration); ok {
			if f.hold != nil {
				select {
				case <-f.hold:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			}
			id = strings.TrimSuffix(id, "/index.json")
			versions := f.versions[id]
			switch {
			case len(versions) == 0:
				return answer(404, "")
			case versions[0] == "500":
				return answer(400, "")
			}
			var leaves []string
			for _, v := range versions {
				v, unlisted := strings.CutPrefix(v, "!")
				leaves = append(leaves, fmt.Sprintf(`{"catalogEntry":{"id":%q,"version":%q,"listed":%v}}`, id, v, !unlisted))
			}
			return answer(200, `{"items":[{"items":[`+strings.Join(leaves, ",")+`]}]}`)
		}
	case "feeds.dev.azure.com":
		if strings.HasSuffix(path, "/packages") && r.URL.Query().Get("directUpstreamId") != "" {
			// This server lists every package, as one that does not
			// know the filter would.
			var out []string
			if r.URL.Query().Get("$skip") == "0" {
				for id, origin := range f.origins {
					out = append(out, fmt.Sprintf(`{"name":%q,"versions":[{"version":"1.0.0","directUpstreamSourceId":%q}]}`, id, origin))
				}
			}
			return answer(200, `{"value":[`+strings.Join(out, ",")+`]}`)
		}
		if strings.HasSuffix(path, "/packages") {
			return answer(200, `{"value":[`+list(f.local, `{"name":%q,"description":"from the feed","versions":[{"version":%q}]}`)+`]}`)
		}
		return answer(200, `{"upstreamSources":[{"id":"gallery-id","name":"NuGet Gallery","protocol":"nuget","location":"https://api.nuget.org/v3/index.json","upstreamSourceType":"public"}]}`)
	case "api.nuget.org", "search.example":
		if f.upstreamDown {
			return answer(403, "")
		}
		if path == "/v3/index.json" {
			return answer(200, `{"version":"3.0.0","resources":[{"@id":"https://search.example/query","@type":"SearchQueryService/3.5.0"},{"@id":"https://api.nuget.org/reg/","@type":"RegistrationsBaseUrl/3.6.0"}]}`)
		}
		if id, ok := strings.CutPrefix(path, "/reg/"); ok {
			id = strings.TrimSuffix(id, "/index.json")
			var leaves []string
			for i, v := range f.public[id] {
				v, unlisted := strings.CutPrefix(v, "!")
				published := time.Date(2026, 1, 1, i, 0, 0, 0, time.UTC).Format(time.RFC3339)
				leaves = append(leaves, fmt.Sprintf(`{"catalogEntry":{"id":%q,"version":%q,"listed":%v,"published":%q}}`, id, v, !unlisted, published))
			}
			if len(leaves) == 0 {
				return answer(404, "")
			}
			return answer(200, `{"items":[{"items":[`+strings.Join(leaves, ",")+`]}]}`)
		}
		return answer(200, `{"data":[`+list(f.upstream, `{"id":%q,"version":%q,"description":"from nuget.org","totalDownloads":42}`)+`]}`)
	}
	return answer(404, "")
}

func (f *azureFeed) asked(host string) (out []*http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.seen {
		if r.URL.Host == host {
			out = append(out, r)
		}
	}
	return out
}

// service connects to the feed with credentials.
func (f *azureFeed) service(t *testing.T) *NugetService {
	t.Helper()
	before := http.DefaultTransport
	http.DefaultTransport = f
	ForgetServiceIndexes()
	t.Cleanup(func() { http.DefaultTransport = before })
	s, err := NewNugetServiceContext(context.Background(), nugetconfig.Source{Name: "corp", URL: "https://pkgs.dev.azure.com/acme/_packaging/corp/nuget/v3/index.json", Username: "build", Password: "feed-token"})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// shown is results as "ID version", "?" for an unconfirmed version.
func shown(results []SearchResult) []string {
	var out []string
	for _, r := range results {
		version := r.Version
		if r.Unconfirmed {
			version = "?" + version
		}
		out = append(out, strings.TrimSpace(r.ID+" "+version))
	}
	slices.Sort(out)
	return out
}

// What nuget.org finds for a feed shows at once without a version. The
// feed then gives the version it serves, which can be older than
// nuget.org's, and drops what it does not have.
func TestAzureSearchConfirmsUpstreamResultsWithTheFeed(t *testing.T) {
	f := &azureFeed{
		local:    []string{"Acme.Json 2.0.0-beta"},
		upstream: []string{"Widget.Json 3.0.0", "Widget.Blocked 1.0.0", "Widget.Hidden 1.0.0", "Widget.Broken 1.0.0"},
		versions: map[string][]string{
			"acme.json":     {"1.0.0", "2.0.0-beta"},
			"widget.json":   {"2.8.0", "2.9.0", "!2.9.1", "3.0.0-rc.1"},
			"widget.hidden": {"!1.0.0"},
			"widget.broken": {"500"},
		},
		hold: make(chan struct{}),
	}
	s := f.service(t)
	var reports [][]string
	var once sync.Once
	results, err := s.SearchProgressContext(context.Background(), "json", SearchOptions{Take: 10}, func(r []SearchResult) {
		reports = append(reports, shown(r))
		if len(r) == 5 {
			once.Do(func() { close(f.hold) })
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	preview := []string{"Acme.Json ?", "Widget.Blocked ?", "Widget.Broken ?", "Widget.Hidden ?", "Widget.Json ?"}
	if !slices.ContainsFunc(reports, func(r []string) bool { return slices.Equal(r, preview) }) {
		t.Errorf("no report showed every result before the feed answered: %q", reports)
	}
	if got, want := shown(results), []string{"Acme.Json 1.0.0", "Widget.Broken", "Widget.Json 2.9.0"}; !slices.Equal(got, want) {
		t.Errorf("results %q, want %q", got, want)
	}
	for _, r := range results {
		if r.ID == "Widget.Json" && (r.Description != "from nuget.org" || r.TotalDownloads == nil || *r.TotalDownloads != 42) {
			t.Errorf("nuget.org's details are gone: %+v", r)
		}
	}

	results, err = s.SearchOptionsContext(context.Background(), "json", 10, true)
	if got, want := shown(results), []string{"Acme.Json 2.0.0-beta", "Widget.Broken", "Widget.Json 3.0.0-rc.1"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("with prereleases: %q, %v, want %q", got, err, want)
	}
}

// The feed's credentials go to Azure alone, never to its upstream.
func TestAzureSearchKeepsCredentialsFromUpstreams(t *testing.T) {
	f := &azureFeed{upstream: []string{"Widget.Json 3.0.0"}, versions: map[string][]string{"widget.json": {"3.0.0"}}}
	if _, err := f.service(t).Search("json", 10); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"api.nuget.org", "search.example"} {
		asked := f.asked(host)
		if len(asked) == 0 {
			t.Errorf("%s was not asked", host)
		}
		for _, r := range asked {
			if got := r.Header.Get("Authorization"); got != "" {
				t.Errorf("%s got the feed's credentials", r.URL)
			}
		}
	}
	for _, host := range []string{"pkgs.dev.azure.com", "feeds.dev.azure.com"} {
		for _, r := range f.asked(host) {
			if user, password, _ := r.BasicAuth(); user != "build" || password != "feed-token" {
				t.Errorf("%s was asked without the feed's credentials", r.URL)
			}
		}
	}
}

// A query that names a private package stays with the feed. The feed finds
// a package by its exact ID even when its upstream cannot be searched.
func TestAzureSearchWithoutTheUpstream(t *testing.T) {
	versions := map[string][]string{"widget.json": {"2.9.0"}, "acme.widget.json": {"1.0.0"}}
	for name, tc := range map[string]struct {
		down, private bool
	}{"private query": {private: true}, "upstream refuses": {down: true}} {
		t.Run(name, func(t *testing.T) {
			f := &azureFeed{local: []string{"Acme.Widget.Json 1.0.0"}, upstream: []string{"Widget.Other 1.0.0"}, versions: versions, upstreamDown: tc.down}
			s := f.service(t)
			results, err := s.SearchProgressContext(context.Background(), "Widget.Json", SearchOptions{Take: 10, PrivateQuery: tc.private}, nil)
			if got, want := shown(results), []string{"Acme.Widget.Json 1.0.0", "Widget.Json 2.9.0"}; err != nil || !slices.Equal(got, want) {
				t.Errorf("results %q, %v, want %q", got, err, want)
			}
			if asked := len(f.asked("api.nuget.org")); tc.private && asked > 0 {
				t.Errorf("a private query reached nuget.org in %d requests", asked)
			}
		})
	}
}

func TestAzureSearchStopsWhenCanceled(t *testing.T) {
	f := &azureFeed{upstream: []string{"Widget.Json 3.0.0"}, hold: make(chan struct{})}
	s := f.service(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := s.SearchProgressContext(ctx, "json", SearchOptions{Take: 10}, func([]SearchResult) { cancel() })
		done <- err
	}()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Errorf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a canceled search still waits for the feed")
	}
}
