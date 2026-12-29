package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/edit"
)

// gradleFloatWorkspace declares com.example:leaf 2.0.+, with gradle.lockfile
// at 2.0.20, the newest its repository has.
func gradleFloatWorkspace(t *testing.T) (root, lockfile string) {
	t.Helper()
	isolateEcosystemHome(t)
	resetEcosystemsAfter(t)
	repo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dir, file := filepath.Split(r.URL.Path)
		version := filepath.Base(dir)
		switch {
		case r.URL.Path == "/com/example/leaf/maven-metadata.xml":
			w.Write([]byte("<metadata><versioning><versions><version>2.0.9</version><version>2.0.20</version></versions></versioning></metadata>"))
		case file == "leaf-"+version+".pom":
			w.Write([]byte("<project><groupId>com.example</groupId><artifactId>leaf</artifactId><version>" + version + "</version></project>"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(repo.Close)
	root = t.TempDir()
	lockfile = filepath.Join(root, "gradle.lockfile")
	mustWriteFile(t, filepath.Join(root, "settings.gradle"), "rootProject.name = 'app'\n")
	mustWriteFile(t, filepath.Join(root, "gradle", "wrapper", "gradle-wrapper.properties"), "distributionUrl=https\\://services.gradle.org/distributions/gradle-9.9.4-bin.zip\n")
	mustWriteFile(t, filepath.Join(root, "build.gradle"), "plugins {\n    id 'java'\n}\nrepositories {\n    maven {\n        url '"+repo.URL+"/'\n        allowInsecureProtocol = true\n    }\n}\ndependencyLocking {\n    lockAllConfigurations()\n}\ndependencies {\n    implementation 'com.example:leaf:2.0.+'\n}\n")
	mustWriteFile(t, lockfile, "# This is a Gradle generated file for dependency locking.\n# Manual edits can break the build and are not advised.\n# This file is expected to be part of source control.\n# To regenerate this file, run: ./gradlew :dependencies --write-locks\ncom.example:leaf:2.0.20=compileClasspath,runtimeClasspath,testCompileClasspath,testRuntimeClasspath\nempty=annotationProcessor,testAnnotationProcessor\n")
	return root, lockfile
}

// A picked version the declared range already allows is in the lockfile or
// nowhere: when guget cannot write it there, the update is refused with no
// rows, in every ecosystem, and the dry run says the same.
func TestPickOnlyTheLockfileCanHoldIsRefusedWhenItIsLeftToRestore(t *testing.T) {
	for _, tc := range []struct {
		name, pkg, version, reason string
		project                    func(*testing.T) (root, lockfile string)
	}{
		{"cargo", "serde", "1.0.190", "Cargo.lock is left to restore: Cargo.lock version 1; --restore asks cargo to move it", func(t *testing.T) (string, string) {
			resetEcosystemsAfter(t)
			root, _ := cargoMoveWorkspace(t, "record")
			useCrateIndex(t, root, "serde", "1.0.190", "1.0.193", "1.0.200")
			return root, filepath.Join(root, "Cargo.lock")
		}},
		{"uv", "idna", "3.6", "uv.lock is left to restore: uv.lock revision 1 is not one guget writes (2 to 5); --restore asks uv to move it", func(t *testing.T) (string, string) {
			root, lockfile := idnaProject(t, "uv", ">=3.6", "3.22", "3.6", "3.7", "3.22")
			mustWriteFile(t, lockfile, strings.Replace(readFile(t, lockfile), "revision = 5", "revision = 1", 1))
			return root, lockfile
		}},
		{"pdm", "idna", "3.7", "pdm.lock is left to restore: ", func(t *testing.T) (string, string) {
			root, lockfile := needsIdna(t)
			manifest := filepath.Join(root, "pyproject.toml")
			mustWriteFile(t, manifest, strings.Replace(readFile(t, manifest), "idna>=3.6", "idna>=3.7", 1))
			return root, lockfile
		}},
		{"gradle", "com.example:leaf", "2.0.9", "gradle.lockfile is left to restore: Gradle would lock com.example:leaf at 2.0.20", gradleFloatWorkspace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, lockfile := tc.project(t)
			before := readFile(t, lockfile)
			for _, flags := range [][]string{{"--dry-run"}, nil} {
				code, stdout, stderr := runHermetic(t, append([]string{"update", tc.pkg, "--version", tc.version, "--project", root, "--format", "json"}, flags...)...)
				doc := decodePlan(t, stdout)
				if code != ExitRefused || len(doc.Changes) != 0 || len(doc.LockfilesBehind) != 0 {
					t.Errorf("%v: code %d, changes %+v, behind %+v", flags, code, doc.Changes, doc.LockfilesBehind)
				}
				if !strings.Contains(stderr, "already allows "+tc.version+", and "+tc.reason) {
					t.Errorf("%v: %s", flags, stderr)
				}
			}
			if readFile(t, lockfile) != before {
				t.Error("the lockfile changed")
			}
		})
	}
}

// A fix of a transitive package lists the edits made: no move in a lockfile
// that holds the version already, and one a restore makes only with it.
func TestTransitiveFixRowsAreTheEditsMade(t *testing.T) {
	row := func(path string, waits bool) transitiveChange {
		return transitiveChange{PlanRow: nuget.PlanRow{Operation: lockMoveOperation, Package: "urllib3", Version: "2.8.1", Path: path}, waits: waits}
	}
	f := &transitiveFix{
		changes: []transitiveChange{row("same/poetry.lock", false), row("moved/pdm.lock", false), row("left/uv.lock", true)},
		locked:  []string{"same/poetry.lock", "moved/pdm.lock"},
		locks:   []edit.Change{{Path: "moved/pdm.lock"}},
	}
	for restore, want := range map[bool][]string{false: {"moved/pdm.lock"}, true: {"moved/pdm.lock", "left/uv.lock"}} {
		var got []string
		for _, row := range f.rows(restore) {
			got = append(got, row.Path)
		}
		if !slices.Equal(got, want) {
			t.Errorf("restore %t: rows for %q, want %q", restore, got, want)
		}
	}
}

// A dynamic version that already takes the picked one is not edited: only the
// lockfile has a row.
func TestGradleFloatKeptHasNoManifestRow(t *testing.T) {
	root, lockfile := gradleFloatWorkspace(t)
	mustWriteFile(t, lockfile, strings.Replace(readFile(t, lockfile), "leaf:2.0.20", "leaf:2.0.9", 1))
	code, stdout, stderr := runHermetic(t, "update", "com.example:leaf", "--version", "2.0.20", "--project", root, "--format", "json")
	if got := planSummary(decodePlan(t, stdout)); code != ExitSuccess || got != "gradle.lockfile update lockfile com.example:leaf 2.0.20" {
		t.Errorf("code %d, rows %q: %s", code, got, stderr)
	}
}
