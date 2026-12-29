package gomod

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Search's versions are pkg.go.dev's. When GOPROXY does not start with
// the public proxy, the output says so, naming the proxy by host only.
func TestSearchNoteNamesAnotherProxy(t *testing.T) {
	_, site := newFakePkgsite(t, []pkgsiteResult{searchResult("go.example/yaml", "go.example/yaml", "v1.0.0", "")}, nil)
	for _, tc := range []struct{ goproxy, want string }{
		{"", ""},
		{DefaultProxy, ""},
		{"https://proxy.golang.org", ""},
		{"off", ""},
		{"direct", "versions from pkg.go.dev, not GOPROXY (direct)"},
		{"https://alice:s3cret@goproxy.corp.example/mod,direct", "versions from pkg.go.dev, not GOPROXY (goproxy.corp.example)"},
	} {
		a := New(Options{PkgSite: site.URL, Env: envOf(map[string]string{"GOPROXY": tc.goproxy, "GOSUMDB": "sum.golang.org"})})
		project := managerProject(t, a, "module m\n")
		if _, err := a.Search(context.Background(), project, "yaml", 5); (err != nil) != (tc.goproxy == "off") {
			t.Fatalf("GOPROXY=%q: %v", tc.goproxy, err)
		}
		if got := a.SearchNote("yaml"); got != tc.want {
			t.Errorf("GOPROXY=%q: SearchNote = %q, want %q", tc.goproxy, got, tc.want)
		}
	}
}

// A search only the proxies answered says nothing of pkg.go.dev.
func TestSearchNoteIsForPkgsitesAnswers(t *testing.T) {
	_, srv := newFakeProxy(t, managerModules)
	up := true
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !up {
			http.Error(w, "down", http.StatusNotFound)
			return
		}
		w.Write([]byte(`{"items":[]}`))
	}))
	t.Cleanup(site.Close)
	const lib = "github.com/acme/lib"
	for _, tc := range []struct {
		name, private string
		up, note      bool
	}{
		{"both answer", "", true, true},
		{"pkg.go.dev does not", "", false, false},
		{"a private path", "github.com/acme/*", true, false},
	} {
		up = tc.up
		a := New(Options{HTTP: srv.Client(), Proxy: srv.URL, PkgSite: site.URL, Env: envOf(map[string]string{"GOPRIVATE": tc.private, "GONOPROXY": "none", "GOSUMDB": "sum.golang.org"})})
		got, err := a.Search(context.Background(), managerProject(t, a, "module m\n"), lib, 5)
		if err != nil || len(got) != 1 || got[0].Name != lib {
			t.Fatalf("%s: %+v, %v", tc.name, got, err)
		}
		if note := a.SearchNote(lib); strings.Contains(note, "pkg.go.dev") != tc.note {
			t.Errorf("%s: note %q", tc.name, note)
		}
	}
}
