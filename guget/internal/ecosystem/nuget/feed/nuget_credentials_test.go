package feed

import (
	"net/http"
	"net/http/httptest"
	"slices"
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

// A host the feed redirects to gets the feed's credentials only when it
// answers 401, as with dotnet restore; the feed's own host always does.
func TestCredentialsAfterARedirect(t *testing.T) {
	for _, tc := range []struct {
		name       string
		sameHost   bool
		challenges bool
		want       []bool // whether each request to the target had credentials
	}{
		{"another host", false, false, []bool{false}},
		{"another host that asks", false, true, []bool{false, true}},
		{"the feed's own host", true, true, []bool{true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []bool
			target := func(w http.ResponseWriter, r *http.Request) {
				user, pass, ok := r.BasicAuth()
				got = append(got, ok)
				if tc.challenges && (user != "u" || pass != "p") {
					w.WriteHeader(http.StatusUnauthorized)
				}
			}
			other := httptest.NewServer(http.HandlerFunc(target))
			defer other.Close()
			mux := http.NewServeMux()
			mux.HandleFunc("/target", target)
			mux.HandleFunc("/package", func(w http.ResponseWriter, r *http.Request) {
				if _, _, ok := r.BasicAuth(); !ok {
					t.Error("the feed got no credentials")
				}
				to := other.URL
				if tc.sameHost {
					to = "/target"
				}
				http.Redirect(w, r, to, http.StatusFound)
			})
			server := httptest.NewServer(mux)
			defer server.Close()
			client := &http.Client{Transport: newAuthTransport(nugetconfig.Source{Name: "corp", URL: server.URL, Username: "u", Password: "p"})}
			resp, err := client.Get(server.URL + "/package")
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || !slices.Equal(got, tc.want) {
				t.Errorf("status %d, credentials sent %v, want %v", resp.StatusCode, got, tc.want)
			}
		})
	}
}
