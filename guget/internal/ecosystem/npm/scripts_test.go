package npm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Each tool's install output, as captured from the tool in
// testdata/installscripts, says whether it skipped install scripts.
func TestSkippedScriptsReadsEachToolsOutput(t *testing.T) {
	for _, tc := range []struct{ file, tool, want string }{
		{"npm-12.2.3.txt", "npm", "npm skipped esbuild's install script (allowScripts)"},
		// npm 11 warns about the same script but runs it.
		{"npm-11.21.3-windows.txt", "npm", ""},
		{"pnpm-10.34.9.txt", "pnpm", "pnpm skipped esbuild's build script (not approved)"},
		{"pnpm-11.29.0.txt", "pnpm", "pnpm skipped esbuild's build script (not approved)"},
		{"pnpm-12.26.0.txt", "pnpm", "pnpm skipped esbuild's build script (not approved)"},
		{"bun-1.4.5.txt", "bun", "bun skipped 2 install scripts (trustedDependencies)"},
		// Another tool's text is not this one's.
		{"npm-12.2.3.txt", "pnpm", ""},
		{"pnpm-11.29.0.txt", "yarn", ""},
	} {
		data, err := os.ReadFile(filepath.Join("testdata", "installscripts", tc.file))
		if err != nil {
			t.Fatal(err)
		}
		output := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
		got, how, _ := strings.Cut(skippedScripts(tc.tool, output), "; ")
		if got != tc.want || (got == "") != (how == "") {
			t.Errorf("%s as %s: %q; %q, want %q", tc.file, tc.tool, got, how, tc.want)
		}
	}
}

// More packages are counted, and a scoped name keeps its scope.
func TestSkippedScriptsNamesFewPackages(t *testing.T) {
	npm := func(n string, pkgs ...string) []string {
		out := []string{"npm warn install-scripts " + n + " had install scripts blocked because they are not covered by allowScripts:"}
		for _, p := range pkgs {
			out = append(out, "npm warn install-scripts   "+p+" (postinstall: node install.js)")
		}
		return append(out, "npm warn install-scripts", "npm warn install-scripts Run `npm install-scripts ls` to review, or `npm install-scripts approve <pkg>` to allow.")
	}
	for _, tc := range []struct {
		tool   string
		output []string
		want   string
	}{
		{"npm", npm("2 packages", "esbuild@0.18.20", "@swc/core@1.3.0"), "npm skipped esbuild's and @swc/core's install scripts (allowScripts)"},
		{"npm", npm("3 packages", "a@1.0.0", "b@1.0.0", "c@1.0.0"), "npm skipped 3 packages' install scripts (allowScripts)"},
		// The list's start went past the output guget keeps.
		{"npm", npm("2 packages", "esbuild@0.18.20")[1:], ""},
		{"pnpm", []string{"Ignored build scripts: esbuild@0.18.20, @swc/core@1.3.0, sharp@0.33.0.", `Run "pnpm approve-builds" to pick which dependencies should be allowed to run scripts.`}, "pnpm skipped 3 packages' build scripts (not approved)"},
		{"bun", []string{"Blocked 1 postinstall. Run `bun pm untrusted` for details."}, "bun skipped 1 install script (trustedDependencies)"},
	} {
		if got, _, _ := strings.Cut(skippedScripts(tc.tool, tc.output), "; "); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.output, got, tc.want)
		}
	}
}

// An install's restore step reads its output for skipped scripts; a
// lockfile update's runs no scripts and reads only npm's peer warnings.
func TestInstallStepReadsSkippedScripts(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "package.json")
	project := ecosystem.Project{Ecosystem: ecosystem.NPM, Tool: "npm", Manifest: manifest, Lockfile: filepath.Join(dir, "package-lock.json")}
	request := func(install bool) ecosystem.RestoreRequest {
		return ecosystem.RestoreRequest{Projects: []ecosystem.Project{project}, Requested: []int{0}, Install: install}
	}
	steps := (&Adapter{}).Restore(request(true))
	if len(steps) != 1 || steps[0].Notice == nil {
		t.Fatalf("steps %+v", steps)
	}
	if got := steps[0].Notice([]string{"npm warn install-scripts 1 package had install scripts blocked because they are not covered by allowScripts:", "npm warn install-scripts   esbuild@0.18.20 (postinstall: node install.js)"}); got != "npm skipped esbuild's install script (allowScripts); npm install-scripts ls reviews them and npm install-scripts approve <package> allows one, then restore again" {
		t.Fatalf("notice %q", got)
	}
	steps = (&Adapter{}).Restore(request(false))
	if len(steps) != 1 || steps[0].Notice == nil {
		t.Fatalf("lockfile steps %+v", steps)
	}
	if got := steps[0].Notice([]string{"npm warn install-scripts 1 package had install scripts blocked because they are not covered by allowScripts:", "npm warn install-scripts   esbuild@0.18.20 (postinstall: node install.js)"}); got != "" {
		t.Fatalf("lockfile notice %q", got)
	}
	if got, _, _ := strings.Cut(steps[0].Notice([]string{"npm warn ERESOLVE overriding peer dependency", "npm warn Could not resolve dependency:", `npm warn peer react@"^18.0.0" from @tanstack/react-query@5.24.1`}), "; "); got != "npm warns: @tanstack/react-query needs peer react@^18.0.0" {
		t.Fatalf("lockfile notice %q", got)
	}
}
