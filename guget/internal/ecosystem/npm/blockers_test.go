package npm

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// peerRegistry serves the vitest pair of the vue study: coverage-v8 4.0.18
// asks for vitest 4.0.18 exactly, 3.2.4 for vitest 3.2.4; ui 4.0.18 asks
// for vitest ^3.2.0 || ^4.0.0, and plugin 2.0.0 for an optional vitest 4.
func peerRegistry(t *testing.T) *httptest.Server {
	t.Helper()
	docs := map[string]string{
		"vitest":              `{"name":"vitest","dist-tags":{"latest":"4.0.18"},"versions":{"3.2.4":{},"3.2.5":{},"4.0.18":{}}}`,
		"@vitest/coverage-v8": `{"name":"@vitest/coverage-v8","dist-tags":{"latest":"4.0.18"},"versions":{"3.2.4":{"peerDependencies":{"vitest":"3.2.4"}},"4.0.18":{"peerDependencies":{"vitest":"4.0.18","@vitest/browser":"4.0.18"},"peerDependenciesMeta":{"@vitest/browser":{"optional":true}}}}}`,
		"@vitest/ui":          `{"name":"@vitest/ui","dist-tags":{"latest":"4.0.18"},"versions":{"3.2.4":{},"4.0.18":{"peerDependencies":{"vitest":"^3.2.0 || ^4.0.0"}}}}`,
		"plugin":              `{"name":"plugin","dist-tags":{"latest":"2.0.0"},"versions":{"1.0.0":{},"2.0.0":{"peerDependencies":{"vitest":"^4.0.0"},"peerDependenciesMeta":{"vitest":{"optional":true}}}}}`,
		"patchy":              `{"name":"patchy","dist-tags":{"latest":"2.0.0"},"versions":{"1.0.0":{},"2.0.0":{"peerDependencies":{"vitest":"^3.2.5"}}}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			io.WriteString(w, `{}`)
			return
		}
		name := strings.ReplaceAll(strings.TrimPrefix(r.URL.Path, "/"), "%2f", "/")
		name = strings.ReplaceAll(name, "%2F", "/")
		doc, ok := docs[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, doc)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A version whose peer the project's own declaration cannot satisfy waits
// for that declaration: coverage-v8 4.0.18 needs vitest 4.0.18, and
// vitest ~3.2.4 allows no such version. A peer range the declaration's
// range can meet, an optional peer, a peer the installed version already
// satisfies, and a package the project only lists as a peer itself do not
// block.
func TestBlockersReadPeerDependencies(t *testing.T) {
	registry := peerRegistry(t)
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"app/package.json": `{"name":"app","devDependencies":{"vitest":"~3.2.4","@vitest/coverage-v8":"3.2.4","@vitest/ui":"3.2.4","plugin":"1.0.0","patchy":"1.0.0"}}`,
		"lib/package.json": `{"name":"lib","peerDependencies":{"vitest":"^3.0.0"},"devDependencies":{"@vitest/coverage-v8":"3.2.4"}}`,
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(map[string]string{"npm_config_registry": registry.URL}), OSV: osv.New(osv.Options{API: "http://127.0.0.1:1"})})
	projects := loadDir(t, a, root)
	app, lib := projects["app/package.json"], projects["lib/package.json"]
	ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{app, lib})

	index := func(p ecosystem.Project, name string) int {
		for i, d := range p.Dependencies {
			if d.Name == name {
				return i
			}
		}
		t.Fatalf("%s does not declare %s", p.Name, name)
		return -1
	}
	describe := func(p ecosystem.Project, bs []ecosystem.Blocker) string {
		var parts []string
		for _, b := range bs {
			parts = append(parts, fmt.Sprintf("%s %s -> %s", p.Dependencies[b.Dep].Name, b.Requested, b.Minimum))
		}
		return strings.Join(parts, "; ")
	}
	for _, tc := range []struct {
		project ecosystem.Project
		name    string
		to      string
		want    string
	}{
		{app, "@vitest/coverage-v8", "4.0.18", "vitest ~3.2.4 -> 4.0.18"},
		{app, "@vitest/ui", "4.0.18", ""},
		{app, "plugin", "2.0.0", ""},
		// ~3.2.4 allows 3.2.5, which install can take.
		{app, "patchy", "2.0.0", ""},
		// lib's consumer provides vitest.
		{lib, "@vitest/coverage-v8", "4.0.18", ""},
		// A version the document does not list knows nothing.
		{app, "@vitest/coverage-v8", "9.9.9", ""},
	} {
		got := describe(tc.project, a.Blockers(tc.project, index(tc.project, tc.name), ecosystem.PublishedVersion{Version: tc.to}))
		if got != tc.want {
			t.Errorf("%s %s %s: %q, want %q", tc.project.Name, tc.name, tc.to, got, tc.want)
		}
	}

	// An installed version that already satisfies the peer does not block,
	// whatever the range says.
	satisfied := app
	satisfied.Dependencies = append([]ecosystem.Dependency(nil), app.Dependencies...)
	satisfied.Dependencies[index(app, "vitest")].Resolved = "4.0.18"
	if got := a.Blockers(satisfied, index(app, "@vitest/coverage-v8"), ecosystem.PublishedVersion{Version: "4.0.18"}); len(got) != 0 {
		t.Errorf("installed 4.0.18: %+v", got)
	}

	// Before Assess has the documents, nothing is known.
	fresh := New(Options{Home: t.TempDir(), Env: envMap(map[string]string{"npm_config_registry": registry.URL}), OSV: osv.New(osv.Options{API: "http://127.0.0.1:1"})})
	if got := fresh.Blockers(app, index(app, "@vitest/coverage-v8"), ecosystem.PublishedVersion{Version: "4.0.18"}); len(got) != 0 {
		t.Errorf("without documents: %+v", got)
	}
}
