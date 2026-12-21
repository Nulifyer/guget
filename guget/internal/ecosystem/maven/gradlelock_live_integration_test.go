//go:build integration

package maven

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// TestGradleLockLiveCentral edits a build of real libraries on Maven
// Central step by step, and wants what the writer writes to be what
// Gradle writes after the same edit. Set GUGET_ORACLE_LIVE=1 to run it;
// it runs Gradle through podman and reads Maven Central.
func TestGradleLockLiveCentral(t *testing.T) {
	if os.Getenv("GUGET_ORACLE_LIVE") == "" {
		t.Skip("set GUGET_ORACLE_LIVE=1 to compare with Gradle on Maven Central")
	}
	const version = "9.9.4"
	build := func(deps ...string) string {
		return "plugins {\n    id 'java-library'\n    id 'maven-publish'\n}\n\nrepositories {\n    mavenCentral()\n}\n\n" +
			"java {\n    sourceCompatibility = '17'\n    targetCompatibility = '17'\n}\n\n" +
			"dependencyLocking {\n    lockAllConfigurations()\n}\n\ndependencies {\n" + indentLines(deps) + "}\n"
	}
	base := []string{
		"testImplementation platform('org.junit:junit-bom:6.0.3')",
		"testImplementation 'org.junit.jupiter:junit-jupiter-api'",
		"testImplementation 'org.junit.jupiter:junit-jupiter-params'",
		"testRuntimeOnly 'org.junit.jupiter:junit-jupiter-engine'",
		"testRuntimeOnly 'org.junit.platform:junit-platform-launcher'",
		"testImplementation 'org.slf4j:slf4j-api:2.0.17'",
		"testImplementation 'org.assertj:assertj-core:3.27.3'",
		"testImplementation 'org.mockito:mockito-core:5.18.0'",
		"testImplementation 'nl.jqno.equalsverifier:equalsverifier:3.19.4'",
		"testRuntimeOnly 'ch.qos.logback:logback-classic:1.5.18'",
	}
	replace := func(deps []string, old, now string) []string {
		out := append([]string(nil), deps...)
		for i := range out {
			out[i] = strings.Replace(out[i], old, now, 1)
		}
		return out
	}
	step1 := replace(replace(base, "mockito-core:5.18.0", "mockito-core:5.20.0"), "assertj-core:3.27.3", "assertj-core:3.26.3")
	step2 := append(append([]string(nil), step1...), "api 'com.google.guava:guava:33.4.8-jre'", "implementation 'com.fasterxml.jackson.core:jackson-databind:2.19.2'")
	step3 := replace(step2, "junit-bom:6.0.3", "junit-bom:6.0.1")
	steps := []struct {
		deps   []string
		update []string
		moves  []ecosystem.LockMove
	}{
		{step1, []string{"org.mockito:mockito-core", "org.assertj:assertj-core"}, []ecosystem.LockMove{{Name: "org.mockito:mockito-core", Version: "5.20.0"}, {Name: "org.assertj:assertj-core", Version: "3.26.3"}}},
		{step2, []string{"com.google.guava:guava", "com.fasterxml.jackson.core:jackson-databind"}, []ecosystem.LockMove{{Name: "com.google.guava:guava", Version: "33.4.8-jre"}, {Name: "com.fasterxml.jackson.core:jackson-databind", Version: "2.19.2"}}},
		{step3, []string{"org.junit:junit-bom"}, []ecosystem.LockMove{{Name: "org.junit:junit-bom", Version: "6.0.1"}}},
	}

	dir := t.TempDir()
	writeLockBuild(t, dir, map[string]string{"settings.gradle": "rootProject.name = 'live'\n", "build.gradle": build(base...)}, "", version)
	if out, err := runGradle(dir, version, ":dependencies", "--write-locks"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	lockPath := filepath.Join(dir, "gradle.lockfile")
	for n, step := range steps {
		gradleDir := t.TempDir()
		if err := os.CopyFS(gradleDir, os.DirFS(dir)); err != nil {
			t.Fatal(err)
		}
		next := build(step.deps...)
		writeLockBuild(t, gradleDir, map[string]string{"build.gradle": next}, "", "")
		if out, err := runGradle(gradleDir, version, ":dependencies", "--update-locks", strings.Join(step.update, ",")); err != nil {
			t.Fatalf("step %d: %v\n%s", n+1, err, out)
		}
		want, err := os.ReadFile(filepath.Join(gradleDir, "gradle.lockfile"))
		if err != nil {
			t.Fatal(err)
		}

		a := New(Options{MavenSettings: filepath.Join(t.TempDir(), "none.xml"), GradleUserHome: t.TempDir()})
		loadTree(t, a, dir)
		before, err := os.ReadFile(filepath.Join(dir, "build.gradle"))
		if err != nil {
			t.Fatal(err)
		}
		change, err := edit.NewChange(filepath.Join(dir, "build.gradle"), before, []byte(next))
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		lock, held, ok, why, err := a.WriteLock(context.Background(), lockPath, []edit.Change{change}, step.moves)
		if err != nil || !ok {
			t.Fatalf("step %d: WriteLock: ok %v, why %q, err %v", n+1, ok, why, err)
		}
		t.Logf("step %d: written in %v; held %q", n+1, time.Since(start).Round(time.Millisecond), held)
		got := lock.After
		if lock.Path == "" {
			got, _ = os.ReadFile(lockPath)
		}
		if string(got) != string(want) {
			t.Fatalf("step %d: lockfile differs from Gradle's\n got:\n%s\nwant:\n%s", n+1, got, want)
		}
		writeLockBuild(t, dir, map[string]string{"build.gradle": next, "gradle.lockfile": string(want)}, "", "")
	}
}
