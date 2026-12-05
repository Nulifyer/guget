package libman

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

func TestCancelledAssessDoesNotPoisonCdnjsCache(t *testing.T) {
	var mu sync.Mutex
	var userAgents []string
	cdnjs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		userAgents = append(userAgents, r.Header.Get("User-Agent"))
		mu.Unlock()
		io.WriteString(w, `{"version":"3.7.1","versions":["3.4.1","3.7.1"]}`)
	}))
	defer cdnjs.Close()
	a := New(Options{CdnjsAPI: cdnjs.URL + "/"})
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "libman.json"), []byte(`{"defaultProvider":"cdnjs","libraries":[{"library":"jquery@3.4.1","destination":"wwwroot/lib/jquery"}]}`), 0o644)
	p := load(t, a, root)["libman.json"]

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if got := ecosystem.AssessAll(cancelled, a, []ecosystem.Project{p})[0][0]; got.Err == "" {
		t.Errorf("cancelled assess = %+v, want an error", got)
	}
	// Also a fetch cancelled while in flight.
	if _, _, err := a.lookupCdnjs(cancelled, "jquery"); err == nil {
		t.Error("lookup with a cancelled context succeeded")
	}
	got := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0][0]
	if got.Err != "" || latestFor(got) != "3.7.1" {
		t.Errorf("fresh assess after a cancelled one = %+v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, ua := range userAgents {
		if ua != ecosystem.UserAgent {
			t.Errorf("cdnjs User-Agent = %q", ua)
		}
	}
}

func TestCdnjsFailureIsNotCached(t *testing.T) {
	var down atomic.Bool
	down.Store(true)
	cdnjs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, `{"version":"3.7.1","versions":["3.4.1","3.7.1"]}`)
	}))
	defer cdnjs.Close()
	a := New(Options{CdnjsAPI: cdnjs.URL + "/"})
	if _, _, err := a.lookupCdnjs(context.Background(), "jquery"); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("first lookup should fail with the status: %v", err)
	}
	down.Store(false)
	if latest, _, err := a.lookupCdnjs(context.Background(), "jquery"); err != nil || latest != "3.7.1" {
		t.Errorf("second lookup = %q, %v", latest, err)
	}
}

// publicRouter sends requests for registry.npmjs.org to srv, so a test can
// stand in for npm's public registry.
type publicRouter struct{ srv *httptest.Server }

func (p publicRouter) Do(req *http.Request) (*http.Response, error) {
	if req.URL.Host == "registry.npmjs.org" {
		target, _ := url.Parse(p.srv.URL)
		req = req.Clone(req.Context())
		req.URL.Scheme, req.URL.Host, req.Host = target.Scheme, target.Host, ""
	}
	return p.srv.Client().Do(req)
}

// auditFixture loads a project with a vendored jquery and acme-internal and
// a filesystem library, against an npm registry that knows the names in
// known and has no bulk advisory endpoint. public serves it as
// registry.npmjs.org; otherwise it is the project's private default
// registry. It returns the assessed project, the names the registry's bulk
// endpoint and OSV were asked about, and the adapter.
func auditFixture(t *testing.T, public bool, known ...string) (*Adapter, ecosystem.Project, []ecosystem.Assessment, []string) {
	t.Helper()
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if slices.Contains(known, r.URL.Path[1:]) {
			io.WriteString(w, `{"dist-tags":{"latest":"9.9.9"},"versions":{"1.0.0":{},"3.4.1":{},"9.9.9":{}}}`)
			return
		}
		http.NotFound(w, r) // includes the bulk advisory endpoint
	}))
	t.Cleanup(registry.Close)
	var mu sync.Mutex
	var osvAsked []string
	osvAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Queries []struct {
				Package struct{ Name string } `json:"package"`
			} `json:"queries"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		for _, q := range body.Queries {
			osvAsked = append(osvAsked, q.Package.Name)
		}
		mu.Unlock()
		results := make([]map[string]any, len(body.Queries))
		json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	t.Cleanup(osvAPI.Close)
	env := map[string]string{}
	if !public {
		env["npm_config_registry"] = registry.URL
	}
	reg := npm.New(npm.Options{HTTP: publicRouter{registry}, Home: t.TempDir(), OSV: osv.New(osv.Options{API: osvAPI.URL}),
		Env: func(k string) string { return env[k] }}).Registry()
	a := New(Options{NPM: reg})
	root := t.TempDir()
	files := map[string]string{
		"App.csproj":                   `<Project Sdk="Microsoft.NET.Sdk.Web"/>`,
		"libman.json":                  `{"libraries":[{"provider":"filesystem","library":"acme-widgets@2.0.0","destination":"wwwroot/vendor/widgets"}]}`,
		"wwwroot/lib/jquery/jquery.js": "/*! jQuery v3.4.1 */",
		"wwwroot/lib/acme-internal/acme-internal.js": "/*! acme-internal v1.0.0 */",
	}
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.WriteFile(path, []byte(content), 0o644)
	}
	projects, warnings := a.Load(root, []string{filepath.Join(root, "App.csproj"), filepath.Join(root, "libman.json")})
	if len(warnings) > 0 || len(projects) != 1 {
		t.Fatalf("projects %+v warnings %v", projects, warnings)
	}
	p := projects[0]
	if len(p.Dependencies) != 3 {
		t.Fatalf("dependencies = %+v", p.Dependencies)
	}
	results := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0]
	mu.Lock()
	defer mu.Unlock()
	return a, p, results, append([]string(nil), osvAsked...)
}

// Vendored folder names and filesystem libraries can be private: only a
// vendored name npm's public registry knows may be audited (which can reach
// OSV) or linked.
func TestVendoredNameConfirmedByPublicRegistry(t *testing.T) {
	a, p, results, osvAsked := auditFixture(t, true, "jquery")
	if !slices.Equal(osvAsked, []string{"jquery"}) {
		t.Errorf("OSV heard %q; want only jquery, which npm's public registry knows", osvAsked)
	}
	for i, d := range p.Dependencies {
		want, wantErr := "", false
		switch d.Name {
		case "jquery":
			want = "https://www.npmjs.com/package/jquery"
		case "acme-internal":
			wantErr = true // unknown to the registry: the lookup failed
		}
		if got := a.PackageURL(d); got != want {
			t.Errorf("PackageURL(%s %s) = %q, want %q", d.Source, d.Name, got, want)
		}
		// Every row but jquery is deliberately not checked, and says so.
		if (results[i].Err != "") != wantErr || ecosystem.Deliberate(results[i].AdvisoryErr) != (d.Name != "jquery") {
			t.Errorf("%s = %+v", d.Name, results[i])
		}
		// A failed lookup names the registry it asked, for the row's
		// explanation.
		if wantErr && results[i].Source != "https://registry.npmjs.org/" {
			t.Errorf("%s: Source = %q, want the npm registry it asked", d.Name, results[i].Source)
		}
	}
}

func TestVendoredNameKnownOnlyToPrivateRegistry(t *testing.T) {
	a, p, results, osvAsked := auditFixture(t, false, "jquery", "acme-internal")
	if len(osvAsked) != 0 {
		t.Errorf("OSV heard %q from a private registry's project", osvAsked)
	}
	for i, d := range p.Dependencies {
		if got := a.PackageURL(d); got != "" {
			t.Errorf("PackageURL(%s %s) = %q, want none", d.Source, d.Name, got)
		}
		if d.Source != ProviderVendored {
			continue
		}
		if r := results[i]; r.Err != "" || latestFor(r) != "9.9.9" || !strings.HasPrefix(r.AdvisoryErr, "not checked: ") {
			t.Errorf("%s = %+v; want it shown with an advisory error", d.Name, r)
		}
	}
}

func TestContractFields(t *testing.T) {
	root, _ := filepath.Abs(filepath.Join(scenarios, "aspnet-react"))
	home := t.TempDir()
	reg := npm.New(npm.Options{Home: home, Env: func(string) string { return "" }}).Registry()
	a := New(Options{NPM: reg})
	web := load(t, a, root)["Web/libman.json"]
	webDir := filepath.Join(root, "Web")
	for _, d := range web.Dependencies {
		want := ecosystem.RoleRuntime
		if d.Kind == "vendored" {
			want = ecosystem.RoleVendored
		}
		if d.Role != want {
			t.Errorf("%s %s role = %q, want %q", d.Kind, d.Name, d.Role, want)
		}
		if d.Kind == "vendored" && !slices.Contains(web.Inputs, d.VersionOwner) {
			t.Errorf("inputs lack the banner file %s", d.VersionOwner)
		}
	}
	for _, want := range []string{web.Manifest, filepath.Join(webDir, "wwwroot", "lib"), filepath.Join(webDir, ".npmrc"), filepath.Join(home, ".npmrc")} {
		if !slices.Contains(web.Inputs, want) {
			t.Errorf("inputs lack %s: %q", want, web.Inputs)
		}
	}

	info := a.Info()
	if info.DisplayName != "LibMan" {
		t.Errorf("info = %+v", info)
	}
	for _, name := range []string{"libman.json", "App.csproj"} {
		matched := false
		for _, glob := range info.Manifests {
			if ok, _ := filepath.Match(glob, name); ok {
				matched = true
			}
		}
		if !matched || !a.Wants(name) {
			t.Errorf("%s: matched by Manifests %v, wanted %v", name, matched, a.Wants(name))
		}
	}
	for _, tc := range []struct {
		dep  ecosystem.Dependency
		want string
	}{
		{ecosystem.Dependency{Name: "jquery", Source: ProviderCdnjs}, "https://cdnjs.com/libraries/jquery"},
		{ecosystem.Dependency{Name: "@microsoft/signalr", Source: ProviderUnpkg}, "https://www.npmjs.com/package/@microsoft/signalr"},
		{ecosystem.Dependency{Name: "bootstrap", Source: ProviderJsDelivr}, "https://www.npmjs.com/package/bootstrap"},
		{ecosystem.Dependency{Name: "gh/owner/repo", Source: ProviderJsDelivr}, ""},
		{ecosystem.Dependency{Name: "widgets", Source: ProviderFileSystem}, ""},
		{ecosystem.Dependency{Name: "bootstrap", Source: ProviderVendored}, ""}, // not confirmed by a lookup
	} {
		if got := a.PackageURL(tc.dep); got != tc.want {
			t.Errorf("PackageURL(%s %s) = %q, want %q", tc.dep.Source, tc.dep.Name, got, tc.want)
		}
	}
}
