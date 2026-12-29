package libman

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/osv/osvtest"
)

// A cdnjs library's versions carry the advisories of the npm package it is
// published from; a GitHub repository has none to ask about.
func TestMarkVersions(t *testing.T) {
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/package/gh/") {
			io.WriteString(w, `{"versions":["1.0.0"]}`)
			return
		}
		io.WriteString(w, `{"version":"3.7.1","versions":["3.4.1","3.7.1"],"autoupdate":{"source":"npm","target":"jquery"}}`)
	}))
	t.Cleanup(cdn.Close)
	registry := httptest.NewServer(http.NotFoundHandler()) // no bulk advisory endpoint
	t.Cleanup(registry.Close)
	mark := func(t *testing.T, fake *osvtest.Fake, library string, declared bool) ecosystem.PackageInfo {
		t.Helper()
		reg := npm.New(npm.Options{Home: t.TempDir(), OSV: fake.Client, Env: func(k string) string {
			return map[string]string{"npm_config_registry": registry.URL}[k]
		}}).Registry()
		a := New(Options{NPM: reg, CdnjsAPI: cdn.URL + "/cdnjs/", JsDelivrAPI: cdn.URL + "/"})
		provider := "cdnjs"
		if strings.HasPrefix(library, "gh/") {
			provider = "jsdelivr"
		}
		root := t.TempDir()
		os.WriteFile(filepath.Join(root, "libman.json"), []byte(`{"libraries":[{"provider":"`+provider+`","library":"`+library+`","destination":"wwwroot/lib/x"}]}`), 0o644)
		p := load(t, a, root)["libman.json"]
		dep := p.Dependencies[0]
		info, err := a.Package(context.Background(), p, dep.Name)
		if err != nil {
			t.Fatal(err)
		}
		if !declared {
			dep = ecosystem.Dependency{Name: info.Name, Source: info.Source}
		}
		return a.MarkVersions(context.Background(), p, dep, info)
	}
	record := osvtest.Record("GHSA-1", "npm", "jquery", "0", "3.5.0")
	for _, declared := range []bool{true, false} {
		fake := osvtest.New(t, record)
		info := mark(t, fake, "jquery-lib@3.4.1", declared)
		if got := osvtest.Marks(info.Versions); got != "3.7.1 3.4.1▲" || info.AdvisoryErr != "" || !slices.Equal(fake.Asked(), []string{"npm:jquery"}) {
			t.Errorf("declared %v: marked %q (%s), asked %q", declared, got, info.AdvisoryErr, fake.Asked())
		}
	}
	fake := osvtest.New(t, record)
	if info := mark(t, fake, "gh/acme/lib@1.0.0", true); !ecosystem.Deliberate(info.AdvisoryErr) || len(fake.Asked()) != 0 {
		t.Errorf("gh library: %q, asked %q", info.AdvisoryErr, fake.Asked())
	}
	if info := mark(t, osvtest.Down(t), "jquery-lib@3.4.1", true); info.AdvisoryErr == "" || ecosystem.Deliberate(info.AdvisoryErr) || osvtest.Marks(info.Versions) != "3.7.1 3.4.1" {
		t.Errorf("OSV down: %q, %s", info.AdvisoryErr, osvtest.Marks(info.Versions))
	}
}
