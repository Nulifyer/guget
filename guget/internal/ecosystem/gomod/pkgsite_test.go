package gomod

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// fakePkgsite serves pkg.go.dev's /v1/search and /v1/module and records
// every request it hears.
type fakePkgsite struct {
	t       *testing.T
	results []pkgsiteResult
	modules map[string]string // module path -> /v1/module JSON
	mu      sync.Mutex
	heard   []string
}

func newFakePkgsite(t *testing.T, results []pkgsiteResult, modules map[string]string) (*fakePkgsite, *httptest.Server) {
	f := &fakePkgsite{t: t, results: results, modules: modules}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakePkgsite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.heard = append(f.heard, r.URL.Path+"?"+r.URL.RawQuery)
	f.mu.Unlock()
	switch {
	case r.URL.Path == "/v1/search":
		if r.URL.Query().Get("q") == "" || r.URL.Query().Get("limit") == "" {
			f.t.Errorf("search without q or limit: %s", r.URL.RawQuery)
		}
		json.NewEncoder(w).Encode(map[string]any{"items": f.results, "total": len(f.results)})
	case strings.HasPrefix(r.URL.Path, "/v1/module/"):
		if doc, ok := f.modules[strings.TrimPrefix(r.URL.Path, "/v1/module/")]; ok && r.URL.Query().Get("licenses") == "true" {
			w.Write([]byte(doc))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"code":404,"message":"not found"}`))
	default:
		http.NotFound(w, r)
	}
}

func (f *fakePkgsite) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.heard...)
}

func searchResult(pkg, mod, version, synopsis string) pkgsiteResult {
	return pkgsiteResult{PackagePath: pkg, ModulePath: mod, Version: version, Synopsis: synopsis}
}

func TestSearchPkgsite(t *testing.T) {
	site, siteSrv := newFakePkgsite(t, []pkgsiteResult{
		searchResult("gopkg.in/yaml.v3", "gopkg.in/yaml.v3", "v3.0.1", "Package yaml implements YAML support."),
		searchResult("sigs.k8s.io/yaml/goyaml.v2", "sigs.k8s.io/yaml", "v1.6.0", ""),
		searchResult("sigs.k8s.io/yaml", "sigs.k8s.io/yaml", "v1.6.0", "Package yaml marshals."),
		searchResult("corp.example/yaml", "corp.example/yaml", "v1.0.0", "A path GOPRIVATE names."),
		searchResult("github.com/acme/lib/yaml", "github.com/acme/lib", "v1.3.0", "Lib's yaml."),
	}, nil)
	proxy, srv := newFakeProxy(t, managerModules)
	a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, PkgSite: siteSrv.URL, Env: envOf(map[string]string{"GOPRIVATE": "corp.example/*", "GOSUMDB": "sum.golang.org"})})
	project := managerProject(t, a, "module m\n")
	ctx := context.Background()

	type view struct{ Name, Description, Latest, Source string }
	summarize := func(rs []ecosystem.SearchResult) []view {
		var out []view
		for _, r := range rs {
			out = append(out, view{r.Name, r.Description, r.Latest, r.Source})
		}
		return out
	}
	got, err := a.Search(ctx, project, "yaml", 3)
	if err != nil {
		t.Fatal(err)
	}
	want := []view{
		{"gopkg.in/yaml.v3", "Package yaml implements YAML support.", "v3.0.1", siteSrv.URL},
		{"sigs.k8s.io/yaml", "", "v1.6.0", siteSrv.URL},
		{"github.com/acme/lib", "Lib's yaml.", "v1.3.0", siteSrv.URL},
	}
	if !reflect.DeepEqual(summarize(got), want) {
		t.Errorf("keyword search:\n got %+v\nwant %+v", summarize(got), want)
	}
	if proxy.requests() != 0 {
		t.Errorf("a keyword query reached the module proxy: %v", proxy.hits)
	}

	// A module path is looked up on the proxy too, and leads.
	got, err = a.Search(ctx, project, "github.com/acme/lib", 5)
	if err != nil || len(got) == 0 || got[0].Name != "github.com/acme/lib" || got[0].Source != srv.URL || got[0].Latest != "v1.3.0" {
		t.Fatalf("path search = %+v, %v", got, err)
	}
	for _, r := range got[1:] {
		if r.Name == "github.com/acme/lib" {
			t.Errorf("github.com/acme/lib listed twice: %+v", got)
		}
	}

	// Nothing that GOPRIVATE names reaches pkg.go.dev.
	before := len(site.requests())
	for _, q := range []string{"corp.example/yaml", "corp.example/secret parser"} {
		if _, err := a.Search(ctx, project, q, 5); err == nil {
			t.Errorf("Search(%q) succeeded", q)
		}
	}
	if heard := site.requests()[before:]; len(heard) > 0 {
		t.Errorf("pkg.go.dev heard a private query: %q", heard)
	}

	off := New(Options{HTTP: srv.Client(), PkgSite: siteSrv.URL, Env: envOf(map[string]string{"GOPROXY": "off", "GOSUMDB": "sum.golang.org"})})
	before = len(site.requests())
	if _, err := off.Search(ctx, project, "yaml", 5); err == nil || !strings.Contains(err.Error(), "GOPROXY=off") {
		t.Errorf("GOPROXY=off: %v", err)
	}
	if heard := site.requests()[before:]; len(heard) > 0 {
		t.Errorf("pkg.go.dev heard a query with GOPROXY=off: %q", heard)
	}
}

// TestPackageDetails fills License and Repository for a public module from
// pkg.go.dev and the proxy's .info Origin, and asks pkg.go.dev nothing about
// a module that is not public.
func TestPackageDetails(t *testing.T) {
	modules := map[string]fakeModule{
		"go.example/vanity": {list: []string{"v1.0.0", "v1.1.0"}, times: map[string]string{"v1.1.0": "2024-03-01T00:00:00Z"},
			origin: "https://git.example/vanity.git"},
		"github.com/acme/lib": {list: []string{"v1.0.0"}},
		"corp.example/secret": {list: []string{"v1.0.0"}},
	}
	site, siteSrv := newFakePkgsite(t, nil, map[string]string{
		"github.com/acme/lib": `{"path":"github.com/acme/lib","version":"v1.0.0","repoUrl":"https://github.com/acme/lib",
			"licenses":[{"types":["Apache-2.0","MIT"],"filePath":"LICENSE","contents":"..."},{"types":["MIT"],"filePath":"x/LICENSE"}]}`,
	})
	_, srv := newFakeProxy(t, modules)

	for _, tt := range []struct {
		name, path, sumdb, private string
		license, repo              string
		asked                      bool
	}{
		{name: "public on a code host", path: "github.com/acme/lib", sumdb: "sum.golang.org", license: "Apache-2.0, MIT", repo: "https://github.com/acme/lib", asked: true},
		{name: "vanity path pkg.go.dev does not know", path: "go.example/vanity", sumdb: "sum.golang.org", repo: "https://git.example/vanity", asked: true},
		{name: "GOSUMDB off", path: "github.com/acme/lib", sumdb: "off"},
		{name: "GONOSUMDB", path: "corp.example/secret", sumdb: "sum.golang.org", private: "corp.example"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := map[string]string{"GOSUMDB": tt.sumdb, "GONOSUMDB": tt.private}
			a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, PkgSite: siteSrv.URL, Env: envOf(env)})
			before := len(site.requests())
			info, err := a.Package(context.Background(), ecosystem.Project{Manifest: filepath.Join(t.TempDir(), "go.mod")}, tt.path)
			if err != nil {
				t.Fatal(err)
			}
			if info.License != tt.license || info.Repository != tt.repo {
				t.Errorf("License %q, Repository %q; want %q, %q", info.License, info.Repository, tt.license, tt.repo)
			}
			heard := site.requests()[before:]
			if asked := len(heard) > 0; asked != tt.asked {
				t.Errorf("pkg.go.dev heard %q", heard)
			}
		})
	}
}
