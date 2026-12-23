package main

import (
	"path/filepath"
	"strings"
	"testing"
)

const mayFail = "restore may fail"

// update --latest-stable writes versions npm refuses together, and says
// which and why. Versions that fit give no warning.
func TestLatestStableWarnsWhatDoesNotFit(t *testing.T) {
	const pinnedUI = `{"devDependencies":{"@vitest/coverage-v8":"^3.2.4","@vitest/ui":"~3.2.4","left-pad":"^3.2.4","vitest":"^3.2.4"}}`
	alone := `{"devDependencies":{"@vitest/coverage-v8":"^3.2.4","@vitest/ui":"^3.2.4","left-pad":"^3.2.4","vitest":"^4.0.18"}}`
	for _, tc := range []struct {
		name, manifest string
		args           []string
		want           string
		warnings       []string
	}{
		{"one package", looseVitest, []string{"vitest"}, alone, []string{
			"vitest 4.0.18 needs @vitest/coverage-v8 >=4.0.18, not ^3.2.4 (package.json); restore may fail",
			"vitest 4.0.18 needs @vitest/ui >=4.0.18, not ^3.2.4 (package.json); restore may fail",
		}},
		{"every package", looseVitest, nil, strings.Replace(movedVitest, `"left-pad":"^3.2.4"`, `"left-pad":"^4.0.18"`, 1), nil},
		{"a pin stays", pinnedUI, nil, strings.Replace(strings.Replace(movedVitest, `"left-pad":"^3.2.4"`, `"left-pad":"^4.0.18"`, 1), `ui":"^4.0.18"`, `ui":"~3.2.4"`, 1), []string{
			"vitest 4.0.18 needs @vitest/ui >=4.0.18, not ~3.2.4 (package.json); restore may fail",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, path := vitestCLIRoot(t, tc.manifest)
			code, stdout, stderr := runHermetic(t, append(append([]string{"update"}, tc.args...), "--latest-stable", "--project", root, "--format", "json")...)
			if code != ExitSuccess {
				t.Fatalf("code %d: %s", code, stderr)
			}
			if got := readFile(t, path); got != tc.want {
				t.Errorf("package.json %s\nwant %s", got, tc.want)
			}
			checkUnmet(t, decodePlan(t, stdout).Warnings, stderr, tc.warnings)
		})
	}
}

// Both move, and the new version of one caps the other below its own.
func TestLatestStableWarnsWhatANewVersionCaps(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "package.json"), `{"name":"web","devDependencies":{"typescript":"^5.3.0","typescript-eslint":"^7.0.0"}}`)
	npmRegistryWith(t, peerDocs{
		"typescript":        {{"5.3.0", ""}, {"7.0.2", ""}},
		"typescript-eslint": {{"7.0.0", ""}, {"8.7.0", `"typescript":">=4.8.4 <6.1.0"`}},
	})
	code, stdout, stderr := runHermetic(t, "update", "--latest-stable", "--project", root, "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("code %d: %s", code, stderr)
	}
	if got := readFile(t, filepath.Join(root, "package.json")); !strings.Contains(got, `"^7.0.2"`) || !strings.Contains(got, `"^8.7.0"`) {
		t.Errorf("package.json %s", got)
	}
	checkUnmet(t, decodePlan(t, stdout).Warnings, stderr, []string{
		"typescript 7.0.2: typescript-eslint 8.7.0 allows typescript >=4.8.4 <6.1.0 only (package.json); restore may fail",
	})
}

// .NET projects say the same of an installed package's upper limit.
func TestLatestStableWarnsPastANuGetLimit(t *testing.T) {
	for _, args := range [][]string{{"update"}, {"update", "Sub"}} {
		root := linkedCLIRoot(t, limitFiles(), limitFeed(false, true))
		code, stdout, stderr := runHermetic(t, append(args, "--latest-stable", "--project", root, "--format", "json")...)
		if code != ExitSuccess {
			t.Fatalf("%v: code %d: %s", args, code, stderr)
		}
		if got := limitVersionsIn(t, root); got != "Auto 1.0.0, Sub 2.0.0" {
			t.Errorf("%v: versions %s", args, got)
		}
		checkUnmet(t, decodePlan(t, stdout).Warnings, stderr, []string{
			"Sub 2.0.0: Auto 1.0.0 allows Sub < 2.0.0 only (T.csproj); restore may fail",
		})
	}
}

// checkUnmet checks that the warnings about versions that do not fit are
// want, in the JSON and once each on stderr.
func checkUnmet(t *testing.T, warnings []string, stderr string, want []string) {
	t.Helper()
	var got []string
	for _, warning := range warnings {
		if strings.Contains(warning, mayFail) {
			got = append(got, warning)
		}
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("warnings %q\nwant %q", got, want)
	}
	if n := strings.Count(stderr, mayFail); n != len(want) {
		t.Errorf("stderr says it %d times, want %d:\n%s", n, len(want), stderr)
	}
}
