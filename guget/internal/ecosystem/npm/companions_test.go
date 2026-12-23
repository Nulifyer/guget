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

// A version is out when a package it needs, or one that needs it, has no
// version left that works with it: too new a Node.js, deprecated, or
// itself without a partner further along. A peer range no version of the
// other lifts is Blockers' to report, and does not count here.
func TestCompanionsHaveNoVersionThatWorks(t *testing.T) {
	const node22 = `,"engines":{"node":">=22"}`
	version := func(v, peers, more string) string {
		return fmt.Sprintf(`%q:{"peerDependencies":{%s}%s}`, v, peers, more)
	}
	docs := map[string]string{
		"vitest":   version("1.0.0", "", "") + "," + version("3.0.0", "", "") + "," + version("4.0.0", "", `,"deprecated":"broken"`) + "," + version("5.0.0", "", node22),
		"ui":       version("1.0.0", `"vitest":"1.0.0"`, "") + "," + version("3.0.0", `"vitest":"3.0.0"`, "") + "," + version("4.0.0", `"vitest":"4.0.0"`, "") + "," + version("5.0.0", `"vitest":"5.0.0"`, ""),
		"theme":    version("1.0.0", `"ui":"^1.0.0"`, "") + "," + version("3.0.0", `"ui":"^3.0.0"`, "") + "," + version("5.0.0", `"ui":"^5.0.0"`, ""),
		"optional": version("1.0.0", "", "") + "," + version("5.0.0", `"vitest":"5.0.0"`, `,"peerDependenciesMeta":{"vitest":{"optional":true}}`),
		"base":     version("1.0.0", "", "") + "," + version("2.0.0", "", ""),
		"capper":   version("1.0.0", `"base":"^1.0.0"`, ""),
	}
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		versions, ok := docs[strings.TrimPrefix(r.URL.Path, "/")]
		if r.Method == http.MethodPost {
			io.WriteString(w, `{}`)
		} else if !ok {
			http.NotFound(w, r)
		} else {
			io.WriteString(w, `{"versions":{`+versions+`}}`)
		}
	}))
	t.Cleanup(registry.Close)
	root := t.TempDir()
	const deps = `"vitest":"^1.0.0","ui":"^1.0.0","theme":"^1.0.0","optional":"^1.0.0","base":"^1.0.0","capper":"^1.0.0"`
	writeFiles(t, root, map[string]string{
		"old/package.json": `{"name":"old","engines":{"node":">=18"},"dependencies":{` + deps + `}}`,
		"new/package.json": `{"name":"new","engines":{"node":">=22"},"dependencies":{` + deps + `}}`,
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(map[string]string{"npm_config_registry": registry.URL}), OSV: osv.New(osv.Options{API: "http://127.0.0.1:1"})})
	projects := loadDir(t, a, root)
	oldNode, newNode := projects["old/package.json"], projects["new/package.json"]
	ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{oldNode, newNode})

	for _, tc := range []struct {
		project  ecosystem.Project
		name, to string
		want     string // package and the newest version it reaches
	}{
		{oldNode, "ui", "5.0.0", "vitest 3.0.0, theme 3.0.0"}, // theme 5 has no ui 5 then
		{oldNode, "ui", "4.0.0", "vitest 3.0.0"},
		{oldNode, "ui", "3.0.0", ""},
		{oldNode, "theme", "5.0.0", "ui 3.0.0"},
		{oldNode, "theme", "3.0.0", ""},
		{oldNode, "vitest", "3.0.0", ""},
		{oldNode, "optional", "5.0.0", "vitest 3.0.0"}, // installed all the same
		{oldNode, "base", "2.0.0", ""},
		{newNode, "ui", "5.0.0", ""},
		{newNode, "ui", "4.0.0", "vitest 5.0.0"},
		{newNode, "theme", "5.0.0", ""},
		{newNode, "vitest", "5.0.0", ""},
	} {
		at := -1
		for i, d := range tc.project.Dependencies {
			if d.Name == tc.name {
				at = i
			}
		}
		for range 2 { // worked out, then kept
			var got []string
			for _, b := range a.Companions(tc.project, at, ecosystem.PublishedVersion{Version: tc.to}, false) {
				got = append(got, tc.project.Dependencies[b.Dep].Name+" "+b.Ceiling)
			}
			if strings.Join(got, ", ") != tc.want {
				t.Errorf("%s: %s %s waits for %q, want %q", tc.project.Name, tc.name, tc.to, got, tc.want)
			}
		}
	}
}
