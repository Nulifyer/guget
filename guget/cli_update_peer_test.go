package main

import (
	"cmp"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCLIUpdateOutdatedWaitsForAnNpmPeer is the replay study's vue case for
// update without a package: @vitest/coverage-v8 4.0.18 needs vitest
// 4.0.18 as a peer. When the run moves vitest too, both move; when vitest
// stays (a hold the bulk respects), coverage-v8 stays with it, with a
// warning, instead of pairing 4.0.18 with vitest 3.
func TestCLIUpdateOutdatedWaitsForAnNpmPeer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	docs := map[string]string{
		"vitest":              `{"name":"vitest","dist-tags":{"latest":"4.0.18"},"versions":{"3.2.4":{},"4.0.18":{}}}`,
		"@vitest/coverage-v8": `{"name":"@vitest/coverage-v8","dist-tags":{"latest":"4.0.18"},"versions":{"3.2.4":{"peerDependencies":{"vitest":"3.2.4"}},"4.0.18":{"peerDependencies":{"vitest":"4.0.18"}}}}`,
	}
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			io.WriteString(w, `{}`)
			return
		}
		name := strings.NewReplacer("%2f", "/", "%2F", "/").Replace(strings.TrimPrefix(r.URL.Path, "/"))
		if doc, ok := docs[name]; ok {
			io.WriteString(w, doc)
			return
		}
		http.NotFound(w, r)
	}))
	defer registry.Close()
	t.Setenv("npm_config_registry", registry.URL)

	for _, tc := range []struct {
		name, vitest string
		want         []string
		warn         string
	}{
		{"both move", "^3.2.4", []string{`"@vitest/coverage-v8":"^4.0.18"`, `"vitest":"^4.0.18"`}, ""},
		{"peer held", "~3.2.4", []string{`"@vitest/coverage-v8":"^3.2.4"`, `"vitest":"~3.2.4"`}, "@vitest/coverage-v8 (npm) left unchanged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			manifest := filepath.Join(root, "package.json")
			mustWriteFile(t, manifest, `{"name":"web","devDependencies":{"@vitest/coverage-v8":"^3.2.4","vitest":"`+tc.vitest+`"}}`)
			code, _, stderr := runHermetic(t, "update", "--all", "--project", root, "--ecosystem", "npm")
			if code != ExitSuccess {
				t.Fatalf("code %d: %s", code, stderr)
			}
			data, err := os.ReadFile(manifest)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.want {
				if !strings.Contains(string(data), want) {
					t.Errorf("package.json lacks %s:\n%s", want, data)
				}
			}
			if tc.warn != "" && !strings.Contains(stderr, tc.warn) {
				t.Errorf("stderr lacks %q:\n%s", tc.warn, stderr)
			}
		})
	}
}

// npmRegistryWith serves docs to the CLI's npm adapter.
func npmRegistryWith(t *testing.T, docs peerDocs) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			io.WriteString(w, `{}`)
			return
		}
		name := strings.NewReplacer("%2f", "/", "%2F", "/").Replace(strings.TrimPrefix(r.URL.Path, "/"))
		versions, ok := docs[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		var list []string
		for _, v := range versions {
			list = append(list, fmt.Sprintf(`%q:{"peerDependencies":{%s}}`, v[0], v[1]))
		}
		fmt.Fprintf(w, `{"name":%q,"dist-tags":{"latest":%q},"versions":{%s}}`, name, versions[len(versions)-1][0], strings.Join(list, ","))
	}))
	t.Cleanup(registry.Close)
	t.Setenv("npm_config_registry", registry.URL)
}

// An update without a package writes the versions it settled, which its dry
// run shows, and they install together: without a lockfile too, where each
// write changes what the next package could move to, where an install takes
// the newest version of the range written, and where a version that moves
// caps another that moves. Nothing is left for a second run.
func TestCLIUpdateOutdatedWritesPeersThatWorkTogether(t *testing.T) {
	const node22 = `},"engines":{"node":">=22"`
	exact := func(v string) [2]string { return [2]string{v, `"vitest":"` + v + `"`} }
	for _, tc := range []struct {
		name, before, after string
		docs                peerDocs
		warn                string
		more                map[string]string // other files; the test compares the one of after
		file                string
	}{
		{"a partner stops for Node.js",
			`{"name":"web","engines":{"node":">=18"},"devDependencies":{"vitest":"^1.0.0","@vitest/ui":"^1.0.0"}}`,
			`{"name":"web","engines":{"node":">=18"},"devDependencies":{"vitest":"^3.2.7","@vitest/ui":"^3.2.7"}}`,
			peerDocs{
				"vitest":     {{"1.6.1", ""}, {"3.2.7", ""}, {"5.1.2", node22}},
				"@vitest/ui": {exact("1.6.1"), exact("3.2.7"), exact("5.1.2")},
			}, "@vitest/ui (npm) stops at 3.2.7", nil, ""},
		// ^8.1.0 would bring in addon 8.6.0, which needs storybook 8.
		{"the range brings in a version that does not fit",
			`{"name":"web","devDependencies":{"storybook":"^11.0.0","addon":"^7.6.0"}}`,
			`{"name":"web","devDependencies":{"storybook":"^11.0.0","addon":"^7.6.2"}}`,
			peerDocs{
				"storybook": {{"7.6.0", ""}, {"8.6.0", ""}, {"11.0.0", ""}},
				"addon":     {{"7.6.0", ""}, {"7.6.2", ""}, {"8.1.0", ""}, {"8.6.0", `"storybook":"^8.6.0"`}},
			}, "addon (npm) stops at 7.6.2", nil, ""},
		// 8.6.0 is old enough for the gate.
		{"the range brings it in past a release-age gate",
			`{"name":"web","devDependencies":{"storybook":"^11.0.0","addon":"^7.6.0"}}`,
			`{"name":"web","devDependencies":{"storybook":"^11.0.0","addon":"^7.6.2"}}`,
			peerDocs{
				"storybook": {{"7.6.0", ""}, {"8.6.0", ""}, {"11.0.0", ""}},
				"addon":     {{"7.6.0", ""}, {"7.6.2", ""}, {"8.1.0", ""}, {"8.6.0", `"storybook":"^8.6.0"`}},
			}, "addon (npm) stops at 7.6.2", map[string]string{".npmrc": "min-release-age=7\n"}, ""},
		{"one that moves caps another",
			`{"name":"web","devDependencies":{"typescript":"^5.3.0","typescript-eslint":"^7.0.0"}}`,
			`{"name":"web","devDependencies":{"typescript":"^6.0.0","typescript-eslint":"^8.7.0"}}`,
			peerDocs{
				"typescript":        {{"5.3.0", ""}, {"6.0.0", ""}, {"7.1.0", ""}},
				"typescript-eslint": {{"7.0.0", ""}, {"8.7.0", `"typescript":">=4.8.4 <6.1.0"`}},
			}, "typescript (npm) stops at 6.0.0 in web, not 7.1.0: typescript-eslint 8.7.0 allows typescript >=4.8.4 <6.1.0 only", nil, ""},
		// The lockfile was left at storybook 7, so an install resolves again.
		{"the range brings it in past a lockfile left behind",
			`{"name":"web","devDependencies":{"storybook":"^11.0.0","addon":"^7.6.0"}}`,
			`{"name":"web","devDependencies":{"storybook":"^11.0.0","addon":"^7.6.0"}}`,
			peerDocs{
				"storybook": {{"7.6.0", ""}, {"8.6.0", ""}, {"11.0.0", ""}},
				"addon":     {{"7.6.0", ""}, {"8.1.0", ""}, {"8.6.0", `"storybook":"^8.6.0"`}},
			}, "addon (npm) left unchanged", map[string]string{
				"package-lock.json": `{"name":"web","lockfileVersion":3,"requires":true,"packages":{"":{"name":"web","devDependencies":{"storybook":"^7.6.0","addon":"^7.6.0"}},"node_modules/storybook":{"version":"7.6.0","dev":true},"node_modules/addon":{"version":"7.6.0","dev":true}}}`,
			}, ""},
		{"an optional peer the project declares",
			`{"name":"web","devDependencies":{"typescript":"^5.3.0","config":"^16.0.0"}}`,
			`{"name":"web","devDependencies":{"typescript":"^5.3.0","config":"^16.5.0"}}`,
			peerDocs{
				"typescript": {{"5.3.0", ""}, {"7.1.0", ""}},
				"config":     {{"16.0.0", ""}, {"16.5.0", `"typescript":"<6.1.0"},"peerDependenciesMeta":{"typescript":{"optional":true}`}},
			}, "typescript (npm) left unchanged in web: config ^16.0.0 allows typescript <6.1.0 only", nil, ""},
		// The lockfile still has the version before the last update.
		{"a lockfile left to restore",
			`{"name":"web","devDependencies":{"typescript":"^5.3.0","typescript-eslint":"^8.7.0"}}`,
			`{"name":"web","devDependencies":{"typescript":"^5.3.0","typescript-eslint":"^8.7.0"}}`,
			peerDocs{
				"typescript":        {{"5.3.0", ""}, {"7.1.0", ""}},
				"typescript-eslint": {{"7.0.0", ""}, {"8.7.0", `"typescript":"<6.1.0"`}},
			}, "typescript (npm) left unchanged in web: typescript-eslint ^8.7.0 allows typescript <6.1.0 only", map[string]string{
				"package-lock.json": `{"name":"web","lockfileVersion":3,"requires":true,"packages":{"":{"name":"web","devDependencies":{"typescript":"^5.3.0","typescript-eslint":"^7.0.0"}},"node_modules/typescript":{"version":"5.3.0","dev":true},"node_modules/typescript-eslint":{"version":"7.0.0","dev":true}}}`,
			}, ""},
		{"a catalog entry of two projects, one on an older Node.js",
			"packages:\n  - a\n  - b\ncatalog:\n  vitest: ^1.0.0\n  '@vitest/ui': ^1.0.0\n",
			"packages:\n  - a\n  - b\ncatalog:\n  vitest: ^3.2.7\n  '@vitest/ui': ^3.2.7\n",
			peerDocs{
				"vitest":     {{"1.6.1", ""}, {"3.2.7", ""}, {"5.1.2", node22}},
				"@vitest/ui": {exact("1.6.1"), exact("3.2.7"), exact("5.1.2")},
			}, "vitest (npm) stops at 3.2.7 in new, not 5.1.2: it shares its version with old", map[string]string{
				"package.json":   `{"name":"root","packageManager":"pnpm@10.24.0"}`,
				"a/package.json": `{"name":"new","devDependencies":{"vitest":"catalog:","@vitest/ui":"catalog:"}}`,
				"b/package.json": `{"name":"old","engines":{"node":">=18"},"devDependencies":{"vitest":"catalog:","@vitest/ui":"catalog:"}}`,
			}, "pnpm-workspace.yaml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			npmRegistryWith(t, tc.docs)
			root := t.TempDir()
			manifest := filepath.Join(root, cmp.Or(tc.file, "package.json"))
			mustWriteFile(t, manifest, tc.before)
			for name, content := range tc.more {
				mustWriteFile(t, filepath.Join(root, name), content)
			}
			args := []string{"update", "--all", "--project", root, "--ecosystem", "npm", "--format", "json"}
			code, planned, stderr := runHermetic(t, append(args, "--dry-run")...)
			if code != ExitSuccess || !strings.Contains(stderr, tc.warn) {
				t.Fatalf("dry run: code %d, want %q in: %s", code, tc.warn, stderr)
			}
			code, written, stderr := runHermetic(t, args...)
			if got := readFile(t, manifest); code != ExitSuccess || got != tc.after {
				t.Fatalf("code %d, package.json:\n%s\nwant:\n%s\n%s", code, got, tc.after, stderr)
			}
			rows := func(out string) string { return fmt.Sprint(decodePlan(t, out).Changes) }
			if rows(planned) != rows(written) {
				t.Errorf("planned %s, wrote %s", rows(planned), rows(written))
			}
			if code, _, stderr = runHermetic(t, args...); code != ExitSuccess || readFile(t, manifest) != tc.after {
				t.Errorf("second run: code %d, package.json:\n%s\n%s", code, readFile(t, manifest), stderr)
			}
		})
	}
}

// In a member's directory, or with --file, a catalog entry moves only as far as the members
// outside it allow, by the peers of what they install beside it.
func TestUpdateInAMemberMindsTheOthersOfItsCatalog(t *testing.T) {
	const typescript, plugin = "typescript 7.0.2 does not work with typescript-eslint 8.7.0 in b, which shares this version and allows >=4.8.4 <6.1.0 only", "plugin 2.0.0 needs host ^2.0.0, but b, which shares this version, has 1.0.0"
	for _, tc := range []struct {
		name, entry, from string
		b                 string
		args              []string
		want              string
		warns             string
		// stays is said with --file, where the project left out is loaded
		// too: the entry then stays, as Ctrl+U leaves it.
		stays string
	}{
		{"a package beside it caps it", "typescript", "^5.3.0", `"typescript-eslint":"^8.0.0"`, nil, "^6.0.3", "", ""},
		{"the stable policy says so", "typescript", "^5.3.0", `"typescript-eslint":"^8.0.0"`, []string{"--update-target", "stable"}, "^7.0.2", typescript,
			"typescript (npm) left unchanged in a: typescript-eslint ^8.0.0 allows typescript >=4.8.4 <6.1.0 only"},
		{"a version named goes past it", "typescript", "^5.3.0", `"typescript-eslint":"^8.0.0"`, []string{"typescript", "--version", "7.0.2"}, "^7.0.2", "", ""},
		{"it needs a package beside it", "plugin", "^1.0.0", `"host":"~1.0.0"`, nil, "^1.5.0", "", ""},
		{"the stable policy says that too", "plugin", "^1.0.0", `"host":"~1.0.0"`, []string{"--update-target", "stable"}, "^2.0.0", plugin,
			"plugin (npm) left unchanged in a: Update host first: ~1.0.0 -> ^2.0.0"},
		{"nothing in the way", "typescript", "^5.3.0", `"host":"~1.0.0"`, nil, "^7.0.2", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			workspace := filepath.Join(root, "pnpm-workspace.yaml")
			mustWriteFile(t, workspace, "packages:\n  - a\n  - b\ncatalog:\n  "+tc.entry+": "+tc.from+"\n")
			mustWriteFile(t, filepath.Join(root, "package.json"), `{"name":"root"}`)
			mustWriteFile(t, filepath.Join(root, "a", "package.json"), `{"name":"a","dependencies":{"`+tc.entry+`":"catalog:"}}`)
			mustWriteFile(t, filepath.Join(root, "b", "package.json"), `{"name":"b","dependencies":{"`+tc.entry+`":"catalog:",`+tc.b+`}}`)
			npmRegistryWith(t, peerDocs{
				"typescript":        {{"5.3.0", ""}, {"6.0.3", ""}, {"7.0.2", ""}},
				"typescript-eslint": {{"8.0.0", `"typescript":">=4.8.4 <5.9.0"`}, {"8.7.0", `"typescript":">=4.8.4 <6.1.0"`}},
				"plugin":            {{"1.0.0", ""}, {"1.5.0", `"host":"^1.0.0"`}, {"2.0.0", `"host":"^2.0.0"`}},
				"host":              {{"1.0.0", ""}, {"2.0.0", ""}},
			})
			before := readFile(t, workspace)
			for _, scope := range [][]string{{"--project", filepath.Join(root, "a")}, {"--project", root, "--file", "a"}} {
				mustWriteFile(t, workspace, before)
				code, _, stderr := runHermetic(t, append(append([]string{"update"}, tc.args...), scope...)...)
				if tc.stays != "" && len(scope) > 2 {
					if got := readFile(t, workspace); code != ExitSuccess || got != before || !strings.Contains(stderr, tc.stays) {
						t.Errorf("%v: code %d, %s\n%s\nwant %q", scope, code, got, stderr, tc.stays)
					}
					continue
				}
				if got := readFile(t, workspace); code != ExitSuccess || !strings.Contains(got, tc.entry+": "+tc.want) {
					t.Errorf("%v: code %d, %s\n%s", scope, code, got, stderr)
				}
				if says := strings.Contains(stderr, "shares this version"); says != (tc.warns != "") || !strings.Contains(stderr, tc.warns) {
					t.Errorf("%v: stderr %s\nwant %q", scope, stderr, tc.warns)
				}
			}
		})
	}
}

// A package of another member that cannot be read may cap the entry: it
// stays, with a warning, and the rest moves.
func TestACatalogEntryStaysWhenAMemberCannotBeWeighed(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "pnpm-workspace.yaml")
	mustWriteFile(t, workspace, "packages:\n  - a\n  - b\ncatalog:\n  typescript: ^5.3.0\n")
	mustWriteFile(t, filepath.Join(root, "package.json"), `{"name":"root"}`)
	mustWriteFile(t, filepath.Join(root, "a", "package.json"), `{"name":"a","dependencies":{"typescript":"catalog:","host":"^1.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, "b", "package.json"), `{"name":"b","dependencies":{"typescript":"catalog:","gone":"^8.0.0"}}`)
	npmRegistryWith(t, peerDocs{"typescript": {{"5.3.0", ""}, {"7.0.2", ""}}, "host": {{"1.0.0", ""}, {"2.0.0", ""}}})
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"update"}, "typescript: ^5.3.0"},
		{[]string{"update", "typescript"}, "typescript: ^7.0.2"}, // named, so written
	} {
		code, _, stderr := runHermetic(t, append(tc.args, "--project", filepath.Join(root, "a"))...)
		if got := readFile(t, workspace); code != ExitPartial || !strings.Contains(got, tc.want) || !strings.Contains(stderr, "gone, beside it in b") {
			t.Errorf("%v: code %d, %s\n%s", tc.args, code, got, stderr)
		}
	}
	if got := readFile(t, filepath.Join(root, "a", "package.json")); !strings.Contains(got, `"host":"^2.0.0"`) {
		t.Errorf("a/package.json %s", got)
	}
}
