package npm

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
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
		"capper":              `{"name":"capper","dist-tags":{"latest":"1.0.0"},"versions":{"1.0.0":{"peerDependencies":{"vitest":"^3.0.0"}}}}`,
		"roomy":               `{"name":"roomy","dist-tags":{"latest":"1.1.0"},"versions":{"1.0.0":{"peerDependencies":{"vitest":"^3.0.0"}},"1.1.0":{"peerDependencies":{"vitest":"^3.0.0 || ^4.0.0"}}}}`,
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
// range can meet, a peer the installed version already satisfies, and a
// package the project only lists as a peer itself do not block. An optional
// peer the project declares does: npm refuses it as well.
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
		{app, "plugin", "2.0.0", "vitest ~3.2.4 -> ^4.0.0"},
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

// A peer that does not match holds an update back under every package
// manager, whether it refuses the tree (npm) or warns (pnpm, yarn, bun),
// until the project's own configuration says to accept it: npm's
// legacy-peer-deps, and pnpm's peerDependencyRules. The settings that
// only make the tool stricter change nothing.
func TestBlockersFollowPeerSettings(t *testing.T) {
	registry := peerRegistry(t)
	manifest := func(packageManager, extra string) string {
		return `{"name":"app","packageManager":"` + packageManager + `","devDependencies":{"vitest":"~3.2.4","@vitest/coverage-v8":"3.2.4"}` + extra + `}`
	}
	npmrc := "registry=" + registry.URL + "\n"
	const blocked = "vitest ~3.2.4 -> 4.0.18"
	for _, tc := range []struct {
		name  string
		files map[string]string
		to    string
		want  string
	}{
		{"npm", map[string]string{"package.json": manifest("npm@11.0.0", ""), ".npmrc": npmrc}, "4.0.18", blocked},
		{"npm strict-peer-deps", map[string]string{"package.json": manifest("npm@11.0.0", ""), ".npmrc": npmrc + "strict-peer-deps=true\n"}, "4.0.18", blocked},
		{"npm legacy-peer-deps", map[string]string{"package.json": manifest("npm@11.0.0", ""), ".npmrc": npmrc + "legacy-peer-deps=true\n"}, "4.0.18", ""},
		{"npm legacy-peer-deps=false", map[string]string{"package.json": manifest("npm@11.0.0", ""), ".npmrc": npmrc + "legacy-peer-deps=false\n"}, "4.0.18", blocked},
		// legacy-peer-deps is npm's: pnpm, yarn and bun read .npmrc
		// without acting on it.
		{"pnpm 10 with npm's legacy-peer-deps", map[string]string{"package.json": manifest("pnpm@10.4.0", ""), ".npmrc": npmrc + "legacy-peer-deps=true\n"}, "4.0.18", blocked},
		{"yarn", map[string]string{"package.json": manifest("yarn@1.22.22", ""), ".npmrc": npmrc + "legacy-peer-deps=true\n"}, "4.0.18", blocked},
		{"bun", map[string]string{"package.json": manifest("bun@1.2.0", ""), ".npmrc": npmrc}, "4.0.18", blocked},
		{"pnpm", map[string]string{"package.json": manifest("pnpm@11.0.0", ""), ".npmrc": npmrc}, "4.0.18", blocked},
		{"pnpm strictPeerDependencies off", map[string]string{"package.json": manifest("pnpm@11.0.0", ""), ".npmrc": npmrc,
			"pnpm-workspace.yaml": "strictPeerDependencies: false\nautoInstallPeers: true\npeerDependencyRules:\n  ignoreMissing:\n    - vitest\n"}, "4.0.18", blocked},
		{"pnpm allowAny", map[string]string{"package.json": manifest("pnpm@11.0.0", ""), ".npmrc": npmrc,
			"pnpm-workspace.yaml": "peerDependencyRules:\n  allowAny:\n    - \"@babel/*\"\n    - vite*\n"}, "4.0.18", ""},
		{"pnpm allowedVersions", map[string]string{"package.json": manifest("pnpm@11.0.0", ""), ".npmrc": npmrc,
			"pnpm-workspace.yaml": "peerDependencyRules:\n  allowedVersions:\n    vitest: \"2 || 3\"\n"}, "4.0.18", ""},
		{"pnpm allowedVersions for another version", map[string]string{"package.json": manifest("pnpm@11.0.0", ""), ".npmrc": npmrc,
			"pnpm-workspace.yaml": "peerDependencyRules:\n  allowedVersions:\n    vitest: \"2\"\n"}, "4.0.18", blocked},
		{"pnpm allowedVersions for this parent", map[string]string{"package.json": manifest("pnpm@11.0.0", ""), ".npmrc": npmrc,
			"pnpm-workspace.yaml": "peerDependencyRules:\n  allowedVersions:\n    \"@vitest/coverage-v8@>=4>vitest\": \"3\"\n"}, "4.0.18", ""},
		{"pnpm allowedVersions for another parent version", map[string]string{"package.json": manifest("pnpm@11.0.0", ""), ".npmrc": npmrc,
			"pnpm-workspace.yaml": "peerDependencyRules:\n  allowedVersions:\n    \"@vitest/coverage-v8@5>vitest\": \"3\"\n    \"@vitest/ui>vitest\": \"3\"\n"}, "4.0.18", blocked},
		{"pnpm allowedVersions in a flow mapping", map[string]string{"package.json": manifest("pnpm@11.0.0", ""), ".npmrc": npmrc,
			"pnpm-workspace.yaml": "peerDependencyRules:\n  allowedVersions: {vitest: \"3\"}\n"}, "4.0.18", ""},
		// pnpm 10 reads the pnpm field of package.json; pnpm 11 does not.
		{"pnpm 10 package.json rules", map[string]string{"package.json": manifest("pnpm@10.4.0", `,"pnpm":{"peerDependencyRules":{"allowedVersions":{"@vitest/coverage-v8>vitest":"3"}}}`), ".npmrc": npmrc}, "4.0.18", ""},
		{"pnpm 10 package.json allowAny", map[string]string{"package.json": manifest("pnpm@10.4.0", `,"pnpm":{"peerDependencyRules":{"allowAny":["vitest"]}}`), ".npmrc": npmrc}, "4.0.18", ""},
		{"pnpm 11 ignores package.json rules", map[string]string{"package.json": manifest("pnpm@11.0.0", `,"pnpm":{"peerDependencyRules":{"allowAny":["vitest"]}}`), ".npmrc": npmrc}, "4.0.18", blocked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeFiles(t, root, tc.files)
			a := New(Options{Home: t.TempDir(), Env: envMap(nil), OSV: osv.New(osv.Options{API: "http://127.0.0.1:1"})})
			app := loadDir(t, a, root)["package.json"]
			ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{app})
			at := -1
			for i, d := range app.Dependencies {
				if d.Name == "@vitest/coverage-v8" {
					at = i
				}
			}
			var parts []string
			for _, b := range a.Blockers(app, at, ecosystem.PublishedVersion{Version: tc.to}) {
				parts = append(parts, fmt.Sprintf("%s %s -> %s", app.Dependencies[b.Dep].Name, b.Requested, b.Minimum))
			}
			if got := strings.Join(parts, "; "); got != tc.want {
				t.Errorf("%q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseAllowedPeer(t *testing.T) {
	for selector, want := range map[string]allowedPeer{
		"react":                      {peer: "react"},
		"@babel/core":                {peer: "@babel/core"},
		"card>react":                 {parent: "card", peer: "react"},
		"button@2>react":             {parent: "button", parentRange: "2", peer: "react"},
		"button@>=2>react":           {parent: "button", parentRange: ">=2", peer: "react"},
		"@a/b@1 || >=3>@c/d":         {parent: "@a/b", parentRange: "1 || >=3", peer: "@c/d"},
		"button@>=2 <4>@types/react": {parent: "button", parentRange: ">=2 <4", peer: "@types/react"},
	} {
		got := parseAllowedPeer(selector, "17 || 18")
		if got.parent != want.parent || got.parentRange != want.parentRange || got.peer != want.peer || strings.Join(got.ranges, ",") != "17,18" {
			t.Errorf("%s: %+v", selector, got)
		}
	}
}

// An installed version whose peer range the move leaves holds it back too:
// coverage-v8 3.2.4 asks for vitest 3.2.4, so vitest waits for coverage-v8
// 4.0.18, and capper allows vitest ^3.0.0 in every version, a limit no
// update lifts. roomy's range allows 1.1.0, which allows vitest 4, and an
// install inside the range can take it.
func TestBlockersReadInstalledPeerRanges(t *testing.T) {
	registry := peerRegistry(t)
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"app/package.json": `{"name":"app","devDependencies":{"vitest":"~3.2.4","@vitest/coverage-v8":"3.2.4","capper":"1.0.0","roomy":"^1.0.0","@vitest/ui":"3.2.4"}}`,
	})
	a := New(Options{Home: t.TempDir(), Env: envMap(map[string]string{"npm_config_registry": registry.URL}), OSV: osv.New(osv.Options{API: "http://127.0.0.1:1"})})
	app := loadDir(t, a, root)["app/package.json"]
	ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{app})
	vitest := -1
	for i := range app.Dependencies {
		d := &app.Dependencies[i]
		d.Resolved = strings.Trim(d.Spec, "~^")
		if d.Name == "vitest" {
			vitest = i
		}
	}
	want := `@vitest/coverage-v8 3.2.4 -> ">=4.0.18" limit ""; capper 1.0.0 -> "" limit "vitest ^3.0.0"`
	// The same holds without a lockfile, for the versions an install takes:
	// coverage-v8 waits for vitest too, so they move together or not at all.
	unlocked := app
	unlocked.Dependencies = slices.Clone(app.Dependencies)
	for i := range unlocked.Dependencies {
		unlocked.Dependencies[i].Resolved = ""
	}
	for _, project := range []*ecosystem.Project{&app, &unlocked} {
		var got []string
		for _, b := range a.Blockers(*project, vitest, ecosystem.PublishedVersion{Version: "4.0.18"}) {
			got = append(got, fmt.Sprintf("%s %s -> %q limit %q", app.Dependencies[b.Dep].Name, b.Requested, b.Minimum, b.Limit))
		}
		if strings.Join(got, "; ") != want {
			t.Fatalf("got %q\nwant %q", strings.Join(got, "; "), want)
		}
	}
	// coverage-v8 asks for vitest 3.2.4 exactly, and no version of it
	// allows 3.2.5.
	if got := a.Blockers(app, vitest, ecosystem.PublishedVersion{Version: "3.2.5"}); len(got) != 1 || got[0].Limit != "vitest 3.2.4" {
		t.Fatalf("3.2.5: %+v", got)
	}
}
