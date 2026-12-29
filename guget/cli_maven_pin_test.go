package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Maven's [1.0.0] and Gradle's strictly are pins under the shared rules:
// update without a package leaves them and counts them, update PACKAGE is
// refused for them, --include-pinned moves them, and the edit keeps the
// brackets or the strictly call.
func TestUpdateTreatsMavenAndGradleFixedVersionsAsPins(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GRADLE_USER_HOME", t.TempDir())
	t.Setenv("MAVEN_HOME", "")
	t.Setenv("M2_HOME", "")
	resetEcosystemsAfter(t)
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		if a.ID() != ecosystem.Maven {
			return a
		}
		return &pinnedAdapter{Adapter: a, versions: []ecosystem.PublishedVersion{{Version: "1.0.5"}, {Version: "1.0.0"}}}
	})
	root := t.TempDir()
	pom := filepath.Join(root, "pinned", "pom.xml")
	mustWriteFile(t, pom, "<project><groupId>g</groupId><artifactId>pinned</artifactId><version>1</version><dependencies>\n"+
		"  <dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>[1.0.0]</version></dependency>\n</dependencies></project>\n")
	mustWriteFile(t, filepath.Join(root, "free", "pom.xml"), "<project><groupId>g</groupId><artifactId>free</artifactId><version>1</version><dependencies>\n"+
		"  <dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0.0</version></dependency>\n</dependencies></project>\n")
	script := filepath.Join(root, "strict", "build.gradle.kts")
	mustWriteFile(t, script, "dependencies {\n    implementation(\"com.example:lib\") { version { strictly(\"1.0.0\") } }\n}\n")
	summary := func(doc planDocument) string {
		var rows []string
		for _, change := range doc.Changes {
			rel, _ := filepath.Rel(root, change.Path)
			rows = append(rows, filepath.ToSlash(rel)+" "+change.Operation+" "+change.Package+" "+change.Version)
		}
		return strings.Join(rows, " | ")
	}
	run := func(args ...string) planDocument {
		t.Helper()
		code, stdout, stderr := runHermetic(t, append(args, "--project", root, "--format", "json")...)
		if code != ExitSuccess {
			t.Fatalf("%v: code %d: %s", args, code, stderr)
		}
		return decodePlan(t, stdout)
	}

	code, stdout, stderr := runHermetic(t, "update", "com.example:lib", "--all", "--version", "1.0.5", "--dry-run", "--project", root, "--format", "json")
	const lib = "com.example:lib 1.0.0 > 1.0.5 pinned"
	if got := neededText(decodePlan(t, stdout).AlsoUpdates); code != ExitRefused || got != lib+", "+lib || !strings.Contains(stderr, "pass --include-pinned to update them") {
		t.Errorf("--all: code %d, lists %q: %s", code, got, stderr)
	}
	doc := run("update", "--all", "--latest", "--dry-run")
	if got := summary(doc); strings.Contains(got, "pinned/pom.xml update") || !strings.Contains(strings.Join(doc.Warnings, "\n"), "2 outdated exact pin(s) left unchanged") {
		t.Errorf("--latest: plan %q, warnings %v", got, doc.Warnings)
	}
	// Named with --file, each pin is refused, as NuGet's is.
	for _, file := range []string{"pinned/pom.xml", "strict/build.gradle.kts"} {
		code, _, stderr := runHermetic(t, "update", "com.example:lib", "--file", file, "--version", "1.0.5", "--project", root, "--format", "json")
		if code != ExitRefused || !strings.Contains(stderr, "pass --include-pinned") {
			t.Errorf("--file %s: code %d, stderr %q", file, code, stderr)
		}
	}
	doc = run("update", "com.example:lib", "--all", "--version", "1.0.5", "--include-pinned")
	if got := summary(doc); doc.Skipped != 0 || strings.Count(got, "update version com.example:lib 1.0.5") != 3 {
		t.Errorf("--include-pinned: skipped %d, plan %q", doc.Skipped, got)
	}
	if data, err := os.ReadFile(pom); err != nil || !strings.Contains(string(data), "<version>[1.0.5]</version>") {
		t.Errorf("%s: %s", pom, data)
	}
	if data, err := os.ReadFile(script); err != nil || !strings.Contains(string(data), `strictly("1.0.5")`) {
		t.Errorf("%s: %s", script, data)
	}
}

// Gradle's "3.12.+" is a hold like npm's "~3.12.0", with or without a
// lockfile: --file refuses to pass it, --all counts it, and
// --include-pinned moves it, keeping its form.
func TestUpdateMovesAGradlePrefixWithIncludePinned(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GRADLE_USER_HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		if a.ID() != ecosystem.Maven {
			return a
		}
		return &pinnedAdapter{Adapter: a, versions: []ecosystem.PublishedVersion{{Version: "4.1.0"}, {Version: "3.12.0"}}}
	})
	root := t.TempDir()
	script := filepath.Join(root, "build.gradle")
	const declared = "dependencies {\n    implementation 'com.example:lib:3.12.+'\n}\n"
	for _, tc := range []struct {
		args   []string
		code   ExitCode
		want   string // the version written
		stderr string
	}{
		{[]string{"com.example:lib", "--file", "build.gradle"}, ExitRefused, "3.12.+", "--include-pinned"},
		{[]string{"--all"}, ExitSuccess, "3.12.+", "1 outdated pinned range(s)"},
		{[]string{"com.example:lib", "--file", "build.gradle", "--include-pinned"}, ExitSuccess, "4.1.+", ""},
		{[]string{"com.example:lib", "--file", "build.gradle", "--include-pinned", "--version", "4.1.0"}, ExitSuccess, "4.1.+", ""},
		{[]string{"--all", "--include-pinned"}, ExitSuccess, "4.1.+", ""},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			mustWriteFile(t, script, declared)
			code, _, stderr := runHermetic(t, append(append([]string{"update"}, tc.args...), "--project", root)...)
			data, err := os.ReadFile(script)
			if err != nil {
				t.Fatal(err)
			}
			if code != tc.code || !strings.Contains(string(data), "com.example:lib:"+tc.want+"'") || !strings.Contains(stderr, tc.stderr) {
				t.Errorf("code %d, want %d; %s\nstderr %s", code, tc.code, data, stderr)
			}
		})
	}
}
