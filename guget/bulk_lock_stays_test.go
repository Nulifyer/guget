package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// raisedLeafWorkspace is a Gradle project that declares leaf 2.0.9 and lib
// 1.0. leaf 2.0.20 and lib 1.1 are out, and lib 1.1 asks for a pre-release of
// leaf above that, which Gradle then takes.
func raisedLeafWorkspace(t *testing.T) (root, lockfile string) {
	t.Helper()
	isolateEcosystemHome(t)
	resetEcosystemsAfter(t)
	released := map[string][]string{"leaf": {"2.0.9", "2.0.20", "2.1.0-rc1"}, "lib": {"1.0", "1.1"}}
	repo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/com/example/"), "/")
		name := parts[0]
		switch {
		case len(parts) == 2 && parts[1] == "maven-metadata.xml" && released[name] != nil:
			fmt.Fprintf(w, "<metadata><versioning><versions><version>%s</version></versions></versioning></metadata>", strings.Join(released[name], "</version><version>"))
		case len(parts) == 3 && slices.Contains(released[name], parts[1]) && parts[2] == name+"-"+parts[1]+".pom":
			needs := ""
			if name == "lib" && parts[1] == "1.1" {
				needs = "<dependencies><dependency><groupId>com.example</groupId><artifactId>leaf</artifactId><version>2.1.0-rc1</version></dependency></dependencies>"
			}
			fmt.Fprintf(w, "<project><groupId>com.example</groupId><artifactId>%s</artifactId><version>%s</version>%s</project>", name, parts[1], needs)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(repo.Close)
	root = t.TempDir()
	lockfile = filepath.Join(root, "gradle.lockfile")
	mustWriteFile(t, filepath.Join(root, "settings.gradle"), "rootProject.name = 'app'\n")
	mustWriteFile(t, filepath.Join(root, "gradle", "wrapper", "gradle-wrapper.properties"), "distributionUrl=https\\://services.gradle.org/distributions/gradle-9.9.4-bin.zip\n")
	mustWriteFile(t, filepath.Join(root, "build.gradle"), "plugins {\n    id 'java'\n}\nrepositories {\n    maven {\n        url '"+repo.URL+"/'\n        allowInsecureProtocol = true\n    }\n}\ndependencyLocking {\n    lockAllConfigurations()\n}\ndependencies {\n    implementation 'com.example:leaf:2.0.9'\n    implementation 'com.example:lib:1.0'\n}\n")
	const in = "=compileClasspath,runtimeClasspath,testCompileClasspath,testRuntimeClasspath\n"
	mustWriteFile(t, lockfile, "# This is a Gradle generated file for dependency locking.\n# Manual edits can break the build and are not advised.\n# This file is expected to be part of source control.\n# To regenerate this file, run: ./gradlew :dependencies --write-locks\n"+
		"com.example:leaf:2.0.9"+in+"com.example:lib:1.0"+in+"empty=annotationProcessor,testAnnotationProcessor\n")
	return root, lockfile
}

// A lockfile row of update without PACKAGE is the version the lockfile holds
// afterwards, which another package's update can decide, and the warning says
// so.
func TestUpdateWithoutPackageRowsAreWhatTheLockfileHolds(t *testing.T) {
	want := "build.gradle update version com.example:leaf 2.0.20 | gradle.lockfile update lockfile com.example:leaf 2.1.0-rc1 | " +
		"build.gradle update version com.example:lib 1.1 | gradle.lockfile update lockfile com.example:lib 1.1"
	for _, flags := range [][]string{{"--dry-run"}, nil} {
		root, lockfile := raisedLeafWorkspace(t)
		code, stdout, stderr := runHermetic(t, append([]string{"update", "--project", root, "--format", "json"}, flags...)...)
		doc := decodePlan(t, stdout)
		if got := planSummary(doc); code != ExitSuccess || got != want {
			t.Errorf("%q: code %d, rows %q, want %q: %s", flags, code, got, want, stderr)
		}
		if note := []string{"com.example:leaf goes to 2.1.0-rc1: another dependency asks for 2.1.0-rc1"}; !slices.Equal(doc.Warnings, note) {
			t.Errorf("%q: warnings %q, want %q", flags, doc.Warnings, note)
		}
		if got := readFile(t, lockfile); flags == nil && !strings.Contains(got, "com.example:leaf:2.1.0-rc1=") {
			t.Errorf("gradle.lockfile:\n%s", got)
		}
	}
}
