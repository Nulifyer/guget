package main

import (
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// When a release-age gate holds back the only newer version, update PACKAGE, u
// and U say which version it holds and which gate, and write nothing.
func TestAnUpdateAReleaseAgeGateHoldsSaysWhy(t *testing.T) {
	const (
		set     = "1.1.0 is less than 3 days old: the configured minimum release age holds it back"
		pinned  = `{"name":"web","packageManager":"%s","dependencies":{"a":"^1.0.0"}}`
		lockV10 = "__metadata:\n  version: 10\n  cacheKey: 10c0\n"
	)
	for _, tc := range []struct{ name, manager, file, text, why string }{
		{"npm", "npm@11.0.0", ".npmrc", "min-release-age=3\n", set},
		{"pnpm 10", "pnpm@10.16.0", "pnpm-workspace.yaml", "minimumReleaseAge: 4320\n", set},
		{"pnpm 11", "pnpm@11.0.0", "", "", "1.1.0 is less than 1 day old: pnpm 11 and later hold new versions back that long by default"},
		{"yarn", "yarn@4.19.0", ".yarnrc.yml", "npmMinimalAgeGate: 3d\n", set},
		{"yarn default", "yarn@4.19.0", "", "", "1.1.0 is less than 1 day old: yarn 4.15 and later hold new versions back that long by default"},
		{"bun", "bun@1.3.0", "bunfig.toml", "[install]\nminimumReleaseAge = 259200\n", set},
		{"no gate", "npm@11.0.0", "", "", ""},
	} {
		// setup writes the project, whose a has a version published an hour ago.
		setup := func(t *testing.T) string {
			isolateNuGetUser(t)
			isolateEcosystemHome(t)
			resetEcosystemsAfter(t)
			registry := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					io.WriteString(w, `{}`)
					return
				}
				fmt.Fprintf(w, `{"name":"a","dist-tags":{"latest":"1.1.0"},"versions":{"1.0.0":{},"1.1.0":{}},"time":{"1.0.0":"1999-01-01T00:00:00Z","1.1.0":%q}}`,
					time.Now().UTC().Add(-time.Hour).Format(time.RFC3339))
			}))
			t.Cleanup(registry.Close)
			t.Setenv("npm_config_registry", registry.URL)
			t.Setenv("YARN_NPM_REGISTRY_SERVER", registry.URL)
			root := t.TempDir()
			files := map[string]string{"package.json": fmt.Sprintf(pinned, tc.manager)}
			switch {
			case strings.HasPrefix(tc.manager, "pnpm"):
				files["pnpm-workspace.yaml"] = "registry: " + registry.URL + "\n"
			case strings.HasPrefix(tc.manager, "yarn"):
				files["yarn.lock"] = lockV10
			}
			if tc.file != "" {
				files[tc.file] += tc.text
			}
			for file, text := range files {
				mustWriteFile(t, filepath.Join(root, file), text)
			}
			return root
		}
		t.Run(tc.name, func(t *testing.T) {
			root := setup(t)
			code, _, stderr := runHermetic(t, "update", "a", "--project", root)
			changed := strings.Contains(readFile(t, filepath.Join(root, "package.json")), "1.1.0")
			if want := "web: nothing newer; " + tc.why + "\n"; code != ExitSuccess || changed != (tc.why == "") || strings.Contains(stderr, want) != (tc.why != "") {
				t.Errorf("exit %d, changed %v, want %q:\n%s", code, changed, want, stderr)
			}
		})
		if tc.why == "" {
			continue
		}
		t.Run(tc.name+", TUI", bubble(func(t *testing.T) {
			g := newGoldenApp(t, setup(t), 200, 40)
			g.m.focus = focusPackages
			for _, key := range []string{"u", "U"} {
				g.selectPackage("a")
				g.press(key)
				g.settle()
				if got := g.m.ctx.StatusLine; !strings.Contains(got, "Nothing newer for a; "+tc.why) {
					t.Errorf("%s: status %q", key, got)
				}
			}
		}))
	}
}
