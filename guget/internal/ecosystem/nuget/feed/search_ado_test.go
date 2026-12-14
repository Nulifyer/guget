package feed

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
)

// azureFeed answers for an Azure DevOps feed and its upstream, nuget.org,
// in place of http.DefaultTransport, and keeps the requests.
type azureFeed struct{ seen chan *http.Request }

func (f azureFeed) RoundTrip(r *http.Request) (*http.Response, error) {
	f.seen <- r
	body := ""
	switch r.URL.Host + r.URL.Path {
	case "pkgs.dev.azure.com/acme/_packaging/corp/nuget/v3/index.json":
		body = `{"version":"3.0.0","resources":[{"@id":"https://pkgs.dev.azure.com/reg/","@type":"RegistrationsBaseUrl/3.6.0"}]}`
	case "feeds.dev.azure.com/acme/_apis/packaging/Feeds/corp":
		body = `{"upstreamSources":[{"protocol":"nuget","location":"https://api.nuget.org/v3/index.json","upstreamSourceType":"public"}]}`
	case "feeds.dev.azure.com/acme/_apis/packaging/Feeds/corp/packages":
		body = `{"value":[]}`
	case "api.nuget.org/v3/index.json":
		body = `{"version":"3.0.0","resources":[{"@id":"https://search.example/query","@type":"SearchQueryService/3.5.0"}]}`
	case "search.example/query":
		body = `{"data":[{"id":"Widget.Json","version":"3.0.0"}]}`
	}
	code := http.StatusOK
	if body == "" {
		code = http.StatusNotFound
	}
	return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// The feed's credentials go to Azure alone, never to its upstream.
func TestAzureSearchKeepsCredentialsFromUpstreams(t *testing.T) {
	f := azureFeed{seen: make(chan *http.Request, 32)}
	before := http.DefaultTransport
	http.DefaultTransport = f
	defer func() { http.DefaultTransport = before }()
	s, err := NewNugetServiceContext(context.Background(), nugetconfig.Source{Name: "corp", URL: "https://pkgs.dev.azure.com/acme/_packaging/corp/nuget/v3/index.json", Username: "build", Password: "feed-token"})
	if err != nil {
		t.Fatal(err)
	}
	if results, err := s.Search("json", 10); err != nil || len(results) != 1 {
		t.Fatalf("search: %v, %v", results, err)
	}
	close(f.seen)
	asked := map[string]bool{}
	for r := range f.seen {
		asked[r.URL.Host] = true
		user, password, ok := r.BasicAuth()
		if strings.HasSuffix(r.URL.Host, ".dev.azure.com") {
			if user != "build" || password != "feed-token" {
				t.Errorf("%s was asked without the feed's credentials", r.URL)
			}
		} else if ok {
			t.Errorf("%s got the feed's credentials", r.URL)
		}
	}
	if !asked["api.nuget.org"] || !asked["search.example"] {
		t.Errorf("the upstream was not searched: %v", asked)
	}
}
