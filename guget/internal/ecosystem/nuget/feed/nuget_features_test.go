package feed

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
)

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
	direct, ok := sourceTransport(nugetconfig.Proxy{}).(*http.Transport)
	if !ok || reflect.ValueOf(direct.Proxy).Pointer() != reflect.ValueOf(http.ProxyFromEnvironment).Pointer() {
		t.Fatal("without a NuGet.Config proxy the environment's proxy applies")
	}
	if direct.MaxIdleConnsPerHost != idleConnsPerHost || sourceTransport(nugetconfig.Proxy{}) != direct {
		t.Fatal("sources without a proxy should share a transport that keeps its connections")
	}
	proxy := nugetconfig.Proxy{URL: "http://proxy.example:3128"}
	if sourceTransport(proxy) != sourceTransport(proxy) {
		t.Fatal("sources behind one proxy should share a transport")
	}
}

// Requests for a source go through the NuGet.Config proxy with its
// credentials, the vulnerability download too. The service index is read
// once for both.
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
	source := nugetconfig.Source{Name: "feed", URL: "http://feed.invalid/index.json", Proxy: nugetconfig.Proxy{URL: proxy.URL, Username: "user", Password: "secret"}}
	if _, err := NewNugetServiceContext(context.Background(), source); err != nil {
		t.Fatal(err)
	}
	if _, err := fetchVulnerabilityData(context.Background(), nugetconfig.VulnerabilitySource{Source: source}); err != nil {
		t.Fatal(err)
	}
	credentials := "Basic " + base64.StdEncoding.EncodeToString([]byte("user:secret"))
	want := []string{
		"http://feed.invalid/index.json " + credentials,
		"http://feed.invalid/vulnerabilities/index.json " + credentials,
		"http://feed.invalid/vulnerabilities/base.json " + credentials,
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("proxy saw:\n%s\nwant:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
}

// TestServiceIndexIsSharedUntilForgotten checks that a source's service
// index is downloaded once for the metadata service and the audit, a failed
// read is not kept, and ForgetServiceIndexes (an explicit reload) makes the
// next read download it again.
func TestServiceIndexIsSharedUntilForgotten(t *testing.T) {
	var reads atomic.Int64
	fail := atomic.Bool{}
	fail.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/index.json" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		reads.Add(1)
		if fail.Load() {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"version":"3.0.0","resources":[{"@id":"http://feed.invalid/registration/","@type":"RegistrationsBaseUrl/3.6.0"}]}`)
	}))
	defer server.Close()
	source := nugetconfig.Source{Name: "feed", URL: server.URL + "/index.json"}
	ctx := context.Background()
	if _, err := NewNugetServiceContext(ctx, source); err == nil {
		t.Fatal("the first read fails")
	}
	fail.Store(false)
	if _, err := NewNugetServiceContext(ctx, source); err != nil {
		t.Fatal(err)
	}
	if data, err := fetchVulnerabilityData(ctx, nugetconfig.VulnerabilitySource{Source: source}); err != nil || !data.none {
		t.Fatalf("vulnerability data = %+v, %v; want none", data, err)
	}
	if got := reads.Load(); got != 2 {
		t.Fatalf("index read %d times, want 2 (the failure, then one shared read)", got)
	}
	ForgetServiceIndexes()
	if _, err := NewNugetServiceContext(ctx, source); err != nil {
		t.Fatal(err)
	}
	if got := reads.Load(); got != 3 {
		t.Fatalf("index read %d times after ForgetServiceIndexes, want 3", got)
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
			_, err := NewNugetServiceContext(context.Background(), nugetconfig.Source{Name: "v2", URL: server.URL + "/api/v2"})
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
	if err := os.WriteFile(plugin, []byte(fakeCredentialPlugin), 0o644); err != nil {
		t.Fatal(err)
	}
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
	restore := SetInteractiveCredentials(true, &prompts)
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
	if InteractiveCredentials() {
		t.Fatal("restore left interactive sign-in on")
	}
}
