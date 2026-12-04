package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
)

// Search asks the source for prereleases with --prerelease or when the
// update target is compatible, and reports downloads and the verified flag
// when the source does.
func TestSearchPrereleaseDownloadsAndVerified(t *testing.T) {
	root := t.TempDir()
	writeCLIProject(t, root, "App", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="test" value="https://packages.example.test/index.json"/></packageSources></configuration>`)
	var mu sync.Mutex
	var prerelease []string
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		mu.Lock()
		prerelease = append(prerelease, request.URL.Query().Get("prerelease"))
		mu.Unlock()
		body := `{"totalHits":2,"data":[` +
			`{"id":"Example.Core","version":"2.0.0-beta","totalDownloads":1700000,"verified":true},` +
			`{"id":"Example.Other","version":"1.0.0"}]}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: request}, nil
	})
	newService := func(_ context.Context, source NugetSource) (*NugetService, error) {
		return &NugetService{sourceName: source.Name, sourceURL: source.URL, searchBase: "https://packages.example.test/search", regBase: "https://packages.example.test/registration/", client: &http.Client{Transport: transport}}, nil
	}
	for _, test := range []struct {
		target string
		args   []string
		want   string
	}{
		{"stable", nil, "false"},
		{"stable", []string{"--prerelease"}, "true"},
		{"compatible", nil, "true"},
		{"compatible-stable", nil, "false"},
	} {
		t.Setenv("GUGET_UPDATE_TARGET", test.target)
		prerelease = nil
		code, stdout, stderr := runCLIWith(t, &cliRuntime{newService: newService}, append([]string{"search", "Example", "--project", root, "--format", "json"}, test.args...)...)
		if code != ExitSuccess {
			t.Fatalf("%s %v: code %d, stderr %s", test.target, test.args, code, stderr)
		}
		if strings.Join(prerelease, ",") != test.want {
			t.Errorf("%s %v: prerelease=%v, want %s", test.target, test.args, prerelease, test.want)
		}
		var document struct {
			Results []map[string]any `json:"results"`
		}
		if err := json.Unmarshal([]byte(stdout), &document); err != nil {
			t.Fatal(err)
		}
		if len(document.Results) != 2 {
			t.Fatalf("results = %v", document.Results)
		}
		first, second := document.Results[0], document.Results[1]
		if first["downloads"] != float64(1700000) || first["verified"] != true {
			t.Errorf("reported values lost: %v", first)
		}
		if downloads, ok := second["downloads"]; !ok || downloads != nil {
			t.Errorf("unreported downloads should be null: %v", second)
		}
		if verified, ok := second["verified"]; !ok || verified != nil {
			t.Errorf("unreported verified should be null: %v", second)
		}
	}
}

func TestNuGetProxyFollowsWebProxyRules(t *testing.T) {
	choose, err := nugetProxyFunc(nugetconfig.Proxy{URL: "proxy.example:8080", Bypass: "*.internal.test,http://localhost,feed.local:81"})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		url, want string
	}{
		{"https://api.nuget.org/v3/index.json", "http://proxy.example:8080"},
		{"https://Feed.INTERNAL.test/index.json", ""}, // wildcard, without case
		{"http://localhost:5000/index.json", ""},      // the entry matches anywhere
		{"https://localhost/index.json", "http://proxy.example:8080"},
		{"http://feed.local:81/index.json", ""},                          // non-default port is part of the target
		{"http://feed.local:80/index.json", "http://proxy.example:8080"}, // default port is not
	} {
		request, _ := http.NewRequest(http.MethodGet, test.url, nil)
		got, err := choose(request)
		if err != nil {
			t.Fatal(err)
		}
		if (got == nil && test.want != "") || (got != nil && got.String() != test.want) {
			t.Errorf("%s: proxy %v, want %q", test.url, got, test.want)
		}
	}
	if sourceTransport(nugetconfig.Proxy{}) != http.DefaultTransport {
		t.Fatal("without a NuGet.Config proxy the environment's proxy applies")
	}
	proxy := nugetconfig.Proxy{URL: "http://proxy.example:3128"}
	if sourceTransport(proxy) != sourceTransport(proxy) {
		t.Fatal("sources behind one proxy should share a transport")
	}
}

// Requests for a source go through the NuGet.Config proxy with its
// credentials, the vulnerability download too.
func TestSourceRequestsUseNuGetConfigProxy(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.String()+" "+r.Header.Get("Proxy-Authorization"))
		mu.Unlock()
		switch r.URL.Path {
		case "/index.json":
			_, _ = io.WriteString(w, `{"version":"3.0.0","resources":[{"@id":"http://feed.invalid/registration/","@type":"RegistrationsBaseUrl/3.6.0"},{"@id":"http://feed.invalid/vulnerabilities/index.json","@type":"VulnerabilityInfo/6.7.0"}]}`)
		case "/vulnerabilities/index.json":
			_, _ = io.WriteString(w, `[{"@name":"base","@id":"http://feed.invalid/vulnerabilities/base.json"}]`)
		case "/vulnerabilities/base.json":
			_, _ = io.WriteString(w, `{}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer proxy.Close()
	source := NugetSource{Name: "feed", URL: "http://feed.invalid/index.json", Proxy: nugetconfig.Proxy{URL: proxy.URL, Username: "user", Password: "secret"}}
	if _, err := NewNugetServiceContext(context.Background(), source); err != nil {
		t.Fatal(err)
	}
	if _, err := fetchVulnerabilityData(context.Background(), vulnerabilitySource{Source: source}); err != nil {
		t.Fatal(err)
	}
	credentials := "Basic " + base64.StdEncoding.EncodeToString([]byte("user:secret"))
	want := []string{
		"http://feed.invalid/index.json " + credentials,
		"http://feed.invalid/index.json " + credentials,
		"http://feed.invalid/vulnerabilities/index.json " + credentials,
		"http://feed.invalid/vulnerabilities/base.json " + credentials,
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("proxy saw:\n%s\nwant:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
}

func TestNuGetV2FeedGetsAClearError(t *testing.T) {
	for name, body := range map[string]string{
		"xml":          "\xef\xbb\xbf  <?xml version=\"1.0\" encoding=\"utf-8\"?><service xmlns=\"http://www.w3.org/2007/app\"><workspace /></service>",
		"no resources": `{"version":"3.0.0","resources":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
			defer server.Close()
			_, err := NewNugetServiceContext(context.Background(), NugetSource{Name: "v2", URL: server.URL + "/api/v2"})
			if !errors.Is(err, errNuGetV2Feed) || !strings.Contains(err.Error(), "V2 feed") {
				t.Fatalf("err = %v, want the V2 feed message", err)
			}
		})
	}
}

// fakeCredentialPlugin is a NuGet V2 credential plugin that records the
// credential request it gets and, when that request lets it prompt, logs a
// device code before answering.
const fakeCredentialPlugin = `#!/bin/sh
echo '{"RequestId":"h1","Type":"Request","Method":"Handshake","Payload":{"ProtocolVersion":"2.0.0","MinimumProtocolVersion":"1.0.0"}}'
read -r handshake
read -r request
printf '%s\n' "$request" > "$GUGET_TEST_PLUGIN_LOG"
id=$(printf '%s' "$request" | sed 's/.*"RequestId":"\([^"]*\)".*/\1/')
case "$request" in
*'"IsNonInteractive":false'*)
	echo 'plugin diagnostics' >&2
	echo '{"RequestId":"log1","Type":"Request","Method":"Log","Payload":{"LogLevel":"Minimal","Message":"To sign in, enter code ABC-123"}}'
	echo '{"RequestId":"log2","Type":"Request","Method":"Log","Payload":{"LogLevel":"Verbose","Message":"verbose detail"}}'
	read -r ack1
	read -r ack2
	printf '%s\n%s\n' "$ack1" "$ack2" >> "$GUGET_TEST_PLUGIN_LOG"
	;;
esac
echo '{"RequestId":"'"$id"'","Type":"Response","Method":"GetAuthenticationCredentials","Payload":{"ResponseCode":"Success","Username":"user","Password":"token"}}'
`

func TestInteractiveSignInLetsCredentialProvidersPrompt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake plugin is a shell script")
	}
	dir := t.TempDir()
	plugin := filepath.Join(dir, "fake-plugin")
	mustWriteFile(t, plugin, fakeCredentialPlugin)
	if err := os.Chmod(plugin, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "requests.log")
	t.Setenv("GUGET_TEST_PLUGIN_LOG", logPath)
	t.Setenv("NUGET_NETCORE_PLUGIN_PATHS", "")
	t.Setenv("NUGET_PLUGIN_PATHS", plugin)
	t.Setenv("NUGET_CREDENTIALPROVIDER_PLUGIN_PATHS", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())
	t.Setenv("PATH", "/usr/bin:/bin") // sh and sed, no nuget-plugin-* tools

	credential, err := fetchFromCredentialProvider("https://private.example.test/index.json", "private", false)
	if err != nil || credential.Password != "token" {
		t.Fatalf("non-interactive: %v %+v", err, credential)
	}
	logged, _ := os.ReadFile(logPath)
	if !strings.Contains(string(logged), `"IsNonInteractive":true`) || !strings.Contains(string(logged), `"CanShowDialog":false`) {
		t.Fatalf("without --interactive the provider must not prompt: %s", logged)
	}

	var prompts bytes.Buffer
	restore := setInteractiveCredentials(true, &prompts)
	credential, err = fetchFromCredentialProvider("https://private.example.test/index.json", "private", false)
	restore()
	if err != nil || credential.Password != "token" {
		t.Fatalf("interactive: %v %+v", err, credential)
	}
	logged, _ = os.ReadFile(logPath)
	if !strings.Contains(string(logged), `"IsNonInteractive":false`) || !strings.Contains(string(logged), `"CanShowDialog":false`) ||
		strings.Count(string(logged), `"ResponseCode":"Success"`) != 2 {
		t.Fatalf("interactive request or log acknowledgements wrong: %s", logged)
	}
	if got := prompts.String(); !strings.Contains(got, "To sign in, enter code ABC-123") || !strings.Contains(got, "plugin diagnostics") || strings.Contains(got, "verbose detail") {
		t.Fatalf("prompt output = %q; want the device code and provider stderr, not verbose logs", got)
	}
	if interactiveCredentials() {
		t.Fatal("restore left interactive sign-in on")
	}
}
