package npm

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestLockfileStillFits: what looks like a changed declaration and is
// not, as real repositories have it, and one that is.
func TestLockfileStillFits(t *testing.T) {
	const pnpm = "lockfileVersion: '9.0'\n\nsettings:\n  autoInstallPeers: true\n\n"
	const packages = "\npackages:\n\n  react@19.0.0:\n    resolution: {integrity: sha512-a}\n\nsnapshots:\n\n  react@19.0.0: {}\n"
	importer := func(specifier string) string {
		return "importers:\n\n  .:\n    devDependencies:\n      react:\n        specifier: " + specifier + "\n        version: 19.0.0\n"
	}
	berry := "__metadata:\n  version: 8\n\n" +
		"\"app@workspace:.\":\n  version: 0.0.0-use.local\n  resolution: \"app@workspace:.\"\n  dependencies:\n    tool: \"patch:tool@npm%3A1.0.0#~/tool.patch\"\n    ts: \"catalog:\"\n  languageName: unknown\n  linkType: soft\n\n" +
		"\"tool@npm:1.0.0\":\n  version: 1.0.0\n  resolution: \"tool@npm:1.0.0\"\n\n" +
		"\"tool@patch:tool@npm%3A1.0.0#~/tool.patch::locator=app%40workspace%3A.\":\n  version: 1.0.0\n  resolution: \"tool@patch:tool@npm%3A1.0.0#~/tool.patch::version=1.0.0&hash=1\"\n  dependencies:\n    dep: \"npm:^2.0.0\"\n\n" +
		"\"dep@npm:^2.0.0\":\n  version: 2.1.0\n  resolution: \"dep@npm:2.1.0\"\n\n" +
		"\"ts@npm:^5.0.0\":\n  version: 5.1.0\n  resolution: \"ts@npm:5.1.0\"\n\n" +
		"\"ts@npm:^4.0.0\":\n  version: 4.9.0\n  resolution: \"ts@npm:4.9.0\"\n"
	tests := map[string]struct {
		files map[string]string
		want  string
		nodes string
	}{
		"dev dependency that is a peer too": {files: map[string]string{
			"package.json":   `{"name":"app","packageManager":"pnpm@10.0.0","peerDependencies":{"react":"^18 || ^19"},"devDependencies":{"react":"19.0.0"}}`,
			"pnpm-lock.yaml": pnpm + importer("19.0.0") + packages,
		}, nodes: "react@19.0.0"},
		"overridden dependency": {files: map[string]string{
			"package.json":   `{"name":"app","packageManager":"pnpm@10.0.0","devDependencies":{"react":"^19.0.0"},"pnpm":{"overrides":{"react@19":"19.0.0"}}}`,
			"pnpm-lock.yaml": pnpm + "overrides:\n  react@19: 19.0.0\n\n" + importer("19.0.0") + packages,
		}, nodes: "react@19.0.0"},
		"pnpm 10 reads resolutions": {files: map[string]string{
			"package.json":   `{"name":"app","packageManager":"pnpm@10.0.0","devDependencies":{"react":"19.0.0"},"resolutions":{"react":"19.0.0"}}`,
			"pnpm-lock.yaml": pnpm + "overrides:\n  react: 19.0.0\n\n" + importer("19.0.0") + packages,
		}, nodes: "react@19.0.0"},
		"runtime pnpm installs": {files: map[string]string{
			"package.json":   `{"name":"app","packageManager":"pnpm@10.0.0","devEngines":{"runtime":{"name":"node","version":"22.0.0","onFail":"download"}}}`,
			"pnpm-lock.yaml": pnpm + "importers:\n\n  .:\n    devDependencies:\n      node:\n        specifier: runtime:22.0.0\n        version: runtime:22.0.0\n",
		}},
		"changed": {files: map[string]string{
			"package.json":   `{"name":"app","packageManager":"pnpm@10.0.0","peerDependencies":{"react":"^18"},"devDependencies":{"react":"18.0.0"}}`,
			"pnpm-lock.yaml": pnpm + importer("19.0.0") + packages,
		}, want: "pnpm-lock.yaml is out of date: it has react 19.0.0, not 18.0.0"},
		"range bun 1.3 takes for the same": {files: map[string]string{
			"package.json": `{"name":"app","packageManager":"bun@1.3.14","dependencies":{"dep":"~0.9.0"}}`,
			"bun.lock":     `{"lockfileVersion":1,"workspaces":{"":{"name":"app","dependencies":{"dep":"^0.9.0"}}},"packages":{"dep":["dep@0.9.0","",{},"sha512-a"]}}`,
		}, nodes: "dep@0.9.0"},
		"range bun 1.4 writes again": {files: map[string]string{
			"package.json": `{"name":"app","packageManager":"bun@1.4.5","dependencies":{"dep":"~0.9.0"}}`,
			"bun.lock":     `{"lockfileVersion":2,"workspaces":{"":{"name":"app","dependencies":{"dep":"^0.9.0"}}},"packages":{"dep":["dep@0.9.0","",{},"sha512-a"]}}`,
		}, want: "bun.lock is out of date: it has dep ^0.9.0, not ~0.9.0"},
		"yarn patch and catalog": {files: map[string]string{
			"package.json": `{"name":"app","packageManager":"yarn@4.10.0","dependencies":{"tool":"patch:tool@npm%3A1.0.0#~/tool.patch","ts":"catalog:"}}`,
			".yarnrc.yml":  "catalog:\n  ts: ^5.0.0\n",
			"yarn.lock":    berry,
		}, nodes: "dep@2.1.0 tool@1.0.0 ts@5.1.0"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for file, body := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			a := New(Options{HTTP: noRegistry{t}, Home: t.TempDir(), Env: func(string) string { return "" }})
			projects, warnings := a.Load(dir, []string{filepath.Join(dir, "package.json")})
			if len(projects) != 1 || len(warnings) > 0 {
				t.Fatalf("projects %v, warnings %v", projects, warnings)
			}
			if got := projects[0].LockOutdated; got != tc.want {
				t.Fatalf("LockOutdated %q, want %q", got, tc.want)
			}
			if tc.want != "" {
				return
			}
			g, err := a.Graph(context.Background(), projects[0])
			if err != nil || g.Approximate {
				t.Fatalf("approximate %v, %v", g.Approximate, err)
			}
			var got []string
			for _, n := range g.Nodes {
				if n.Name != "node" {
					got = append(got, n.Name+"@"+n.Version)
				}
			}
			slices.Sort(got)
			if s := strings.Join(got, " "); s != tc.nodes {
				t.Errorf("got %q, want %q", s, tc.nodes)
			}
		})
	}
}

// noRegistry fails the test when anything is looked up.
type noRegistry struct{ t *testing.T }

func (n noRegistry) Do(req *http.Request) (*http.Response, error) {
	n.t.Errorf("looked up %s", req.URL)
	return nil, errors.New("offline")
}
