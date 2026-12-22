package npm

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// graphEdges renders a graph as sorted "name@version" lines: direct nodes
// marked with *, and one "a -> b" line per edge.
func graphEdges(g ecosystem.Graph) []string {
	var out []string
	for _, n := range g.Nodes {
		id := n.Name + "@" + n.Version
		if n.Direct {
			out = append(out, "* "+id)
		}
		for _, r := range n.Requires {
			out = append(out, id+" -> "+g.Nodes[r.Node].Name+"@"+g.Nodes[r.Node].Version)
		}
	}
	sort.Strings(out)
	return out
}

func loadGraphFixture(t *testing.T, tool string) (*Adapter, map[string]ecosystem.Project) {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("testdata", "graph", tool))
	if err != nil {
		t.Fatal(err)
	}
	a := New(Options{Home: t.TempDir(), Env: func(string) string { return "" }})
	files := []string{filepath.Join(root, "package.json")}
	if _, err := os.Stat(filepath.Join(root, "pnpm-workspace.yaml")); err == nil {
		files = append(files, filepath.Join(root, "pnpm-workspace.yaml"))
	}
	projects, warnings := a.Load(root, files)
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	byName := map[string]ecosystem.Project{}
	for _, p := range projects {
		byName[p.Name] = p
	}
	return a, byName
}

// TestGraphFromEveryLockfile reads the same workspace as each package
// manager locked it. The fixtures were written by npm 11, pnpm 12, yarn
// 1.22, bun 1.4, and yarn 4.19 from one fake registry: root needs dep-a
// ^1 (1.2.0, which needs dep-b ^2.1.0), dep-b ^3, with-opt (optional mid),
// with-peer (peer alpha), and dev left-pad; app needs dep-a 1.0.0 and the
// workspace package lib, which needs zeta and dev @corp/thing.
func TestGraphFromEveryLockfile(t *testing.T) {
	root := []string{
		"* dep-a@1.2.0", "* dep-b@3.0.0", "* left-pad@1.3.0", "* with-opt@1.0.0", "* with-peer@1.0.0",
		"dep-a@1.2.0 -> dep-b@2.1.0", "with-opt@1.0.0 -> mid@1.0.0",
	}
	peer := "with-peer@1.0.0 -> alpha@1.0.0"
	app := []string{
		"* dep-a@1.0.0", "* lib@0.2.0", "dep-a@1.0.0 -> dep-b@2.1.0",
		"lib@0.2.0 -> @corp/thing@1.5.0", "lib@0.2.0 -> zeta@1.0.0",
	}
	lib := []string{"* @corp/thing@1.5.0", "* zeta@1.0.0"}
	for _, tc := range []struct {
		tool, from string
		peers      bool // whether the tool installs peers
	}{
		{"npm", "package-lock.json", true},
		{"pnpm", "pnpm-lock.yaml", true},
		{"yarn", "yarn.lock", false},
		{"bun", "bun.lock", true},
		{"berry", "yarn.lock", false},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			a, projects := loadGraphFixture(t, tc.tool)
			wantRoot := append([]string{}, root...)
			if tc.peers {
				wantRoot = append(wantRoot, peer)
			}
			for name, want := range map[string][]string{"root": wantRoot, "app": app, "lib": lib} {
				p, ok := projects[name]
				if !ok {
					t.Fatalf("no project %s", name)
				}
				g, err := a.Graph(context.Background(), p)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if g.From != tc.from {
					t.Errorf("%s: From = %q", name, g.From)
				}
				sort.Strings(want)
				if got := graphEdges(g); strings.Join(got, "\n") != strings.Join(want, "\n") {
					t.Errorf("%s graph:\n%s\nwant:\n%s", name, strings.Join(got, "\n"), strings.Join(want, "\n"))
				}
			}
		})
	}
}

// Without the registry, what an outdated lockfile has stays and the rest
// has no version; with nothing left to estimate, the lockfile's graph says
// that it is outdated; and without a lockfile either there is none.
func TestGraphOfflineSaysTheLockfileIsOutdated(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"package.json": `{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0","b":"^1.0.0"}}`,
		"package-lock.json": `{"name":"app","version":"1.0.0","lockfileVersion":3,"packages":{
			"":{"name":"app","version":"1.0.0","dependencies":{"a":"^1.0.0"}},
			"node_modules/a":{"version":"1.0.0"}}}`,
		"moved/package.json": `{"name":"moved","version":"1.0.0","dependencies":{"a":"^2.0.0"}}`,
		"moved/package-lock.json": `{"name":"moved","version":"1.0.0","lockfileVersion":3,"packages":{
			"":{"name":"moved","version":"1.0.0","dependencies":{"a":"^1.0.0"}},
			"node_modules/a":{"version":"1.0.0"}}}`,
		"bare/package.json": `{"name":"bare","dependencies":{"a":"^1.0.0"}}`,
	})
	a := New(Options{Home: t.TempDir(), Env: func(string) string { return "" }, HTTP: offline{}})
	projects, _ := a.Load(dir, []string{filepath.Join(dir, "package.json"), filepath.Join(dir, "moved", "package.json"), filepath.Join(dir, "bare", "package.json")})
	for _, p := range projects {
		g, err := a.Graph(context.Background(), p)
		switch p.Name {
		case "app":
			if p.LockOutdated != "package-lock.json is out of date: it lacks b" {
				t.Errorf("LockOutdated = %q", p.LockOutdated)
			}
			if err != nil || !g.Approximate || g.Incomplete != "b: registry.npmjs.org: offline" || strings.Join(graphEdges(g), " ") != "* a@1.0.0 * b@" {
				t.Errorf("graph %v, Approximate %v, Incomplete %q, err %v", graphEdges(g), g.Approximate, g.Incomplete, err)
			}
		case "moved":
			if err != nil || g.Approximate || !strings.HasPrefix(g.Outdated, "package-lock.json is out of date: it has a ^1.0.0, not ^2.0.0") || strings.Join(graphEdges(g), " ") != "* a@1.0.0" {
				t.Errorf("graph %v, Outdated %q, err %v", graphEdges(g), g.Outdated, err)
			}
		case "bare":
			if err == nil {
				t.Errorf("no lockfile and no registry gave %v", graphEdges(g))
			}
		}
	}
}

type offline struct{}

func (offline) Do(*http.Request) (*http.Response, error) { return nil, errors.New("offline") }

func TestBunKeySegments(t *testing.T) {
	for key, want := range map[string]string{
		"dep-b":                "dep-b",
		"app/dep-a/dep-b":      "app|dep-a|dep-b",
		"@corp/thing/zeta":     "@corp/thing|zeta",
		"@a/b/@c/d":            "@a/b|@c/d",
		"lib/@corp/thing/x-y":  "lib|@corp/thing|x-y",
		"@corp/app/@corp/lib":  "@corp/app|@corp/lib",
		"@corp/app/dep/@s/pkg": "@corp/app|dep|@s/pkg",
	} {
		if got := strings.Join(bunKeySegments(key), "|"); got != want {
			t.Errorf("%s: %s, want %s", key, got, want)
		}
	}
}

func TestPnpmGraphFollowsAliasesAndVersion6Keys(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"package.json": `{"name":"root","dependencies":{"old":"npm:left-pad@^1","react-dom":"^18"}}`,
		"pnpm-lock.yaml": `lockfileVersion: '6.0'

importers:

  .:
    dependencies:
      old:
        specifier: npm:left-pad@^1
        version: /left-pad@1.3.0
      react-dom:
        specifier: ^18
        version: 18.3.1(react@18.3.1)

packages:

  /left-pad@1.3.0:
    resolution: {integrity: sha512-x}
    dev: false

  /react-dom@18.3.1(react@18.3.1):
    resolution: {integrity: sha512-y}
    dependencies:
      react: 18.3.1
      scheduler: 0.23.2
    dev: false

  /react@18.3.1:
    resolution: {integrity: sha512-z}

  /scheduler@0.23.2:
    resolution: {integrity: sha512-w}
`,
	})
	g, err := lockfileGraph(mustRead(t, filepath.Join(dir, "pnpm-lock.yaml")), ecosystem.Project{Manifest: filepath.Join(dir, "package.json"), Lockfile: filepath.Join(dir, "pnpm-lock.yaml")})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(graphEdges(g.graph), "\n")
	want := strings.Join([]string{
		"* left-pad@1.3.0", "* react-dom@18.3.1",
		"react-dom@18.3.1 -> react@18.3.1", "react-dom@18.3.1 -> scheduler@0.23.2",
	}, "\n")
	if got != want {
		t.Errorf("graph:\n%s\nwant:\n%s", got, want)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestGraphEdgeSpecs checks the range each edge carries: the dependent's
// declared range where the lockfile records it, and none where it records
// only the resolved version (pnpm snapshots, but for peers).
func TestGraphEdgeSpecs(t *testing.T) {
	for _, tc := range []struct {
		tool string
		want []string
	}{
		{"npm", []string{"dep-a@1.2.0 -> dep-b@2.1.0 ^2.1.0", "with-opt@1.0.0 -> mid@1.0.0 ^1.0.0", "with-peer@1.0.0 -> alpha@1.0.0 ^1.0.0"}},
		{"pnpm", []string{"dep-a@1.2.0 -> dep-b@2.1.0 ", "with-opt@1.0.0 -> mid@1.0.0 ", "with-peer@1.0.0 -> alpha@1.0.0 ^1.0.0"}},
		{"yarn", []string{"dep-a@1.2.0 -> dep-b@2.1.0 ^2.1.0", "with-opt@1.0.0 -> mid@1.0.0 ^1.0.0"}},
		{"bun", []string{"dep-a@1.2.0 -> dep-b@2.1.0 ^2.1.0", "with-opt@1.0.0 -> mid@1.0.0 ^1.0.0", "with-peer@1.0.0 -> alpha@1.0.0 ^1.0.0"}},
		{"berry", []string{"dep-a@1.2.0 -> dep-b@2.1.0 ^2.1.0", "with-opt@1.0.0 -> mid@1.0.0 ^1.0.0"}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			a, projects := loadGraphFixture(t, tc.tool)
			g, err := a.Graph(context.Background(), projects["root"])
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, n := range g.Nodes {
				for _, e := range n.Requires {
					got = append(got, n.Name+"@"+n.Version+" -> "+g.Nodes[e.Node].Name+"@"+g.Nodes[e.Node].Version+" "+e.Spec)
				}
			}
			sort.Strings(got)
			if strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
				t.Errorf("edges:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
			// A linked workspace package's edges come from its own manifest
			// or importer, which every lockfile records with ranges.
			app, err := a.Graph(context.Background(), projects["app"])
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range app.Nodes {
				for _, e := range n.Requires {
					if n.Name == "lib" && app.Nodes[e.Node].Name == "zeta" && e.Spec != "^1.0.0" {
						t.Errorf("lib -> zeta spec = %q, want ^1.0.0", e.Spec)
					}
				}
			}
		})
	}
}
