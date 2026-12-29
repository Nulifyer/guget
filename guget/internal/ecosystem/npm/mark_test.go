package npm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv/osvtest"
)

// markRegistry serves one document for every package, and answers the bulk
// advisory endpoint with status, logging the versions it is asked about.
func markRegistry(t *testing.T, status int) (*httptest.Server, func() []string) {
	var mu sync.Mutex
	var bulk []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/security/advisories/bulk") {
			io.WriteString(w, `{"dist-tags":{"latest":"3.0.0"},"versions":{"1.0.0":{"engines":{"node":">=10"}},"1.0.1":{"engines":{"node":">=10"}},"2.0.0":{},"3.0.0":{"engines":{"node":">=20"}}}}`)
			return
		}
		var body map[string][]string
		json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		for name, versions := range body {
			bulk = append(bulk, name+" "+strings.Join(versions, " "))
		}
		mu.Unlock()
		w.WriteHeader(status)
		if status == http.StatusOK {
			io.WriteString(w, `{"lib":[{"title":"Bad thing","severity":"high","url":"https://example.test/1","vulnerable_versions":"<1.0.1"}]}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(bulk)
	}
}

func TestMarkVersions(t *testing.T) {
	// The npm registry itself, reached through the router, unless npmrc
	// names another.
	mark := func(t *testing.T, srv *httptest.Server, fake *osvtest.Fake, npmrc, name string, declared bool) ecosystem.PackageInfo {
		t.Helper()
		root := t.TempDir()
		writeFiles(t, root, map[string]string{
			"package.json":      `{"name":"app","engines":{"node":">=18"},"dependencies":{"` + name + `":"1.0.0"}}`,
			"package-lock.json": `{"lockfileVersion":3,"packages":{"":{},"node_modules/` + name + `":{"version":"1.0.0"}}}`,
			".npmrc":            npmrc,
		})
		a := New(Options{HTTP: &hostRouter{srv: srv}, Home: t.TempDir(), Env: envMap(nil), OSV: fake.Client})
		p := loadDir(t, a, root)["package.json"]
		info, err := a.Package(context.Background(), p, name)
		if err != nil {
			t.Fatal(err)
		}
		dep := p.Dependencies[0]
		if !declared {
			dep = ecosystem.Dependency{Name: name, Source: info.Source}
		}
		return a.MarkVersions(context.Background(), p, dep, info)
	}
	const want = "3.0.0✗ 2.0.0 1.0.1✓ 1.0.0▲✓"
	const unmarked = "3.0.0✗ 2.0.0 1.0.1✓ 1.0.0✓"
	for _, declared := range []bool{true, false} {
		srv, bulk := markRegistry(t, http.StatusOK)
		fake := osvtest.New(t)
		info := mark(t, srv, fake, "", "lib", declared)
		if got := osvtest.Marks(info.Versions); got != want || info.AdvisoryErr != "" || !info.Versions[0].WarnOnly {
			t.Errorf("marked %q (%s), want %q", got, info.AdvisoryErr, want)
		}
		if got := bulk(); !slices.Equal(got, []string{"lib 3.0.0 2.0.0 1.0.1 1.0.0"}) || len(fake.Asked()) != 0 {
			t.Errorf("registry was asked %q, OSV %q", got, fake.Asked())
		}

		// A public package goes to OSV when the registry has no answer.
		srv, _ = markRegistry(t, http.StatusNotFound)
		record := osvtest.Record("GHSA-1", "npm", "lib", "0", "1.0.1")
		fake = osvtest.New(t, record)
		info = mark(t, srv, fake, "", "lib", declared)
		if got := osvtest.Marks(info.Versions); got != want || !slices.Equal(fake.Asked(), []string{"npm:lib"}) {
			t.Errorf("from OSV: marked %q (%s), asked %q", got, info.AdvisoryErr, fake.Asked())
		}

		// A private one never does.
		for _, private := range []struct{ name, npmrc string }{
			{"lib", "registry=https://npm.corp.test/\n"},
			{"@acme/lib", "@acme:registry=https://npm.corp.test/\n"},
			{"@acme/lib", "//registry.npmjs.org/:_authToken=tok\n"},
		} {
			fake = osvtest.New(t, record, osvtest.Record("GHSA-2", "npm", "@acme/lib", "0", "1.0.1"))
			info = mark(t, srv, fake, private.npmrc, private.name, declared)
			if got := osvtest.Marks(info.Versions); len(fake.Asked()) != 0 || !ecosystem.Deliberate(info.AdvisoryErr) || got != unmarked {
				t.Errorf("%s with %q: OSV was asked %q; %q, %s", private.name, private.npmrc, fake.Asked(), info.AdvisoryErr, got)
			}
		}
	}
	srv, _ := markRegistry(t, http.StatusNotFound)
	info := mark(t, srv, osvtest.Down(t), "", "lib", true)
	if got := osvtest.Marks(info.Versions); info.AdvisoryErr == "" || ecosystem.Deliberate(info.AdvisoryErr) || got != unmarked {
		t.Errorf("nothing answers: %q, %s", info.AdvisoryErr, got)
	}
}
