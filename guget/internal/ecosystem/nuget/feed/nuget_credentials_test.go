package feed

import (
	"net/http"
	"net/http/httptest"
	"testing"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
)

func TestAuthTransportSurfacesForbiddenWithoutProvider(t *testing.T) {
	t.Setenv("NUGET_PLUGIN_PATHS", "")
	t.Setenv("NUGET_NETCORE_PLUGIN_PATHS", "")
	t.Setenv("NUGET_CREDENTIALPROVIDER_PLUGIN_PATHS", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	var sawAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	transport := newAuthTransport(nugetconfig.Source{Name: "feed", URL: server.URL, Username: "u", Password: "p"})
	request, _ := http.NewRequest(http.MethodGet, server.URL, nil)
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusForbidden || sawAuth == "" {
		t.Fatalf("status = %d, auth sent = %v; want the 403 surfaced after Basic auth", response.StatusCode, sawAuth != "")
	}
}

func TestAuthTransportDefaultsGitHubPackagesUser(t *testing.T) {
	github := newAuthTransport(nugetconfig.Source{Name: "github", URL: "https://nuget.pkg.github.com/owner/index.json"})
	if github.username != "nobody" || github.password != "" {
		t.Fatalf("GitHub Packages default credentials = %q/%q", github.username, github.password)
	}
	configured := newAuthTransport(nugetconfig.Source{Name: "github", URL: "https://nuget.pkg.github.com/owner/index.json", Username: "me", Password: "token"})
	if configured.username != "me" {
		t.Fatalf("configured GitHub credentials were replaced: %q", configured.username)
	}
	if other := newAuthTransport(nugetconfig.Source{Name: "other", URL: "https://feed.test/index.json"}); other.username != "" {
		t.Fatalf("non-GitHub source got default username %q", other.username)
	}
}
