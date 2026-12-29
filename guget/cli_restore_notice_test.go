package main

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// npmPrints makes the npm on PATH print a captured output of npm's.
func npmPrints(t *testing.T, name string) {
	t.Helper()
	captured, err := filepath.Abs(filepath.Join("internal", "ecosystem", "npm", "testdata", filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GUGET_FAKE_TOOL_OUTPUT", captured)
}

// A restore says what the package manager's success hides as the TUI does
// (noticeOf), once on stderr and once in the document, whichever command
// asked for it.
func TestCLIRestoreSaysWhatNPMsSuccessHides(t *testing.T) {
	for _, output := range []struct{ name, file, want string }{
		{"script", "installscripts/npm-12.2.3.txt", "web: npm skipped esbuild's install script (allowScripts); npm install-scripts ls reviews them"},
		{"peer", "peers/npm-11.21.3-overriding.txt", "web: npm warns: @tanstack/react-query needs peer react@^18.0.0 (+1 more); "},
		{"clean", "peers/npm-11.21.3-clean.txt", ""},
	} {
		for _, args := range [][]string{
			{"restore", "--ecosystem", "npm"},
			{"add", "is-odd", "--file", "web/package.json", "--version", "1.0.0", "--restore"},
			{"update", "--ecosystem", "npm", "--restore"},
		} {
			t.Run(output.name+"/"+args[0], func(t *testing.T) {
				root, calls := lockfileEditWorkspace(t)
				registry, _ := npmRegistry(t, map[string]string{
					"left-pad": `{"name":"left-pad","dist-tags":{"latest":"1.3.0"},"versions":{"1.0.0":{},"1.3.0":{}}}`,
					"shared":   `{"name":"shared","dist-tags":{"latest":"1.0.0"},"versions":{"1.0.0":{}}}`,
				})
				t.Setenv("npm_config_registry", registry.URL+"/")
				npmPrints(t, output.file)
				code, stdout, stderr := runHermetic(t, append(args, "--project", root, "--format", "json")...)
				if code != ExitSuccess || len(runsIn(t, calls)) == 0 {
					t.Fatalf("exit %d, npm ran %q\n%s", code, runsIn(t, calls), stderr)
				}
				var doc struct{ Warnings []string }
				if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
					t.Fatal(err)
				}
				doc.Warnings = slices.DeleteFunc(doc.Warnings, func(w string) bool { return !strings.HasPrefix(w, "web: npm ") })
				if output.want == "" {
					if len(doc.Warnings) > 0 || strings.Contains(stderr, "guget: warning: web: npm ") {
						t.Errorf("warnings %q\n%s", doc.Warnings, stderr)
					}
					return
				}
				if len(doc.Warnings) != 1 || !strings.HasPrefix(doc.Warnings[0], output.want) {
					t.Errorf("warnings %q, want %q", doc.Warnings, output.want)
				}
				if strings.Count(stderr, "guget: warning: "+output.want) != 1 {
					t.Errorf("stderr lacks one %q:\n%s", output.want, stderr)
				}
			})
		}
	}
}
