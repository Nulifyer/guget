package main

import (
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
