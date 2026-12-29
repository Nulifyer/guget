package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// npmRegistry serves packuments by name and an empty bulk advisory answer,
// counting the packument requests. A name mapped to "" fails with 500.
func npmRegistry(t *testing.T, packuments map[string]string) (*httptest.Server, *int32) {
	t.Helper()
	var asked int32
	srv := serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			io.WriteString(w, `{}`)
			return
		}
		atomic.AddInt32(&asked, 1)
		doc, ok := packuments[strings.TrimPrefix(r.URL.Path, "/")]
		switch {
		case !ok:
			http.NotFound(w, r)
		case doc == "":
			http.Error(w, "down", http.StatusInternalServerError)
		default:
			io.WriteString(w, doc)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &asked
}

// npmLockedWorkspace is an npm project with a package-lock.json, declaring
// each package at ^1.0.0 and locking it at 1.0.0.
func npmLockedWorkspace(t *testing.T, names ...string) string {
	t.Helper()
	root := t.TempDir()
	var specs, locked []string
	for _, name := range names {
		specs = append(specs, `"`+name+`": "^1.0.0"`)
		locked = append(locked, `"node_modules/`+name+`": {"version": "1.0.0"}`)
	}
	mustWriteFile(t, filepath.Join(root, "web", "package.json"), "{\n  \"name\": \"web\",\n  \"dependencies\": {"+strings.Join(specs, ", ")+"}\n}\n")
	mustWriteFile(t, filepath.Join(root, "web", "package-lock.json"), `{"name": "web", "lockfileVersion": 3, "requires": true, "packages": {"": {"name": "web", "dependencies": {`+
		strings.Join(specs, ", ")+`}}, `+strings.Join(locked, ", ")+`}}`)
	return root
}

// update --version inside the declared range asks the registry what npm
// update would pick, as u knows it from the TUI's assessment: npm's own
// pick moves package-lock.json alone, any other version edits
// package.json. A registry that fails leaves the manifest edit with a
// warning. The registry gives no tarballs, so package-lock.json is left
// to the restore.
func TestUpdateVersionMakesNpmsOwnMoveInTheLockfile(t *testing.T) {
	bubble(testUpdateVersionMakesNpmsOwnMoveInTheLockfile)(t)
}

func testUpdateVersionMakesNpmsOwnMoveInTheLockfile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	srv, _ := npmRegistry(t, map[string]string{
		"left-pad": `{"name":"left-pad","dist-tags":{"latest":"1.3.0"},"versions":{"1.0.0":{},"1.2.0":{},"1.3.0":{},"2.0.0":{}}}`,
		"broken":   "",
	})
	t.Setenv("npm_config_registry", srv.URL+"/")
	root := npmLockedWorkspace(t, "broken", "left-pad")
	plan := func(name, version string, want ExitCode, flags ...string) (string, string) {
		t.Helper()
		code, stdout, stderr := runHermetic(t, append([]string{"update", name, "--project", root, "--file", "web/package.json", "--version", version, "--dry-run", "--format", "json"}, flags...)...)
		if code != want {
			t.Fatalf("%s %s: code %d: %s", name, version, code, stderr)
		}
		return planSummary(decodePlan(t, stdout)), stderr
	}

	if got, stderr := plan("left-pad", "1.3.0", ExitRefused); got != "" || !strings.Contains(stderr, "--restore asks npm to move it") {
		t.Errorf("npm's pick without --restore: plan %q, stderr %s", got, stderr)
	}
	if got, _ := plan("left-pad", "1.3.0", ExitSuccess, "--restore"); got != "package-lock.json update lockfile left-pad 1.3.0" {
		t.Errorf("npm's pick: plan %q", got)
	}
	// A manifest edit changes package.json alone.
	if got, _ := plan("left-pad", "1.2.0", ExitSuccess); got != "package.json update version left-pad 1.2.0" {
		t.Errorf("below npm's pick: plan %q", got)
	}
	if got, _ := plan("left-pad", "2.0.0", ExitSuccess); got != "package.json update version left-pad 2.0.0" {
		t.Errorf("past the range: plan %q", got)
	}
	if got, stderr := plan("broken", "1.3.0", ExitPartial); got != "package.json update version broken 1.3.0" || !strings.Contains(stderr, "the manifest is edited instead") {
		t.Errorf("failing registry: plan %q, stderr %s", got, stderr)
	}
}

// pinnedAdapter answers Assess with versions for every dependency, so an
// update can find what is outdated without a registry.
type pinnedAdapter struct {
	ecosystem.Adapter
	versions []ecosystem.PublishedVersion
}

func (p *pinnedAdapter) Assess(_ context.Context, projects []ecosystem.Project, emit func(project, dep int, a ecosystem.Assessment)) {
	for i, project := range projects {
		for j := range project.Dependencies {
			emit(i, j, ecosystem.Assessment{Versions: p.versions})
		}
	}
}

// The pin rule holds in every ecosystem: update without a package leaves
// exact pins (Cargo's =1.0.0) where they are and counts them, update PACKAGE
// exits 4 and lists them, and --include-pinned moves them keeping their form.
func TestUpdateLeavesExactPinsOfEveryEcosystemToInclusion(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CARGO_HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		if a.ID() != ecosystem.Cargo {
			return a
		}
		return &pinnedAdapter{Adapter: a, versions: []ecosystem.PublishedVersion{{Version: "1.0.5"}, {Version: "1.0.0"}}}
	})
	root := t.TempDir()
	pinned := filepath.Join(root, "pinned", "Cargo.toml")
	mustWriteFile(t, pinned, "[package]\nname = \"pinned\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde = \"=1.0.0\"\n")
	mustWriteFile(t, filepath.Join(root, "free", "Cargo.toml"), "[package]\nname = \"free\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde = \"1.0.0\"\n")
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
		code, stdout, stderr := runHermetic(t, append(args, "--project", root, "--dry-run", "--format", "json")...)
		if code != ExitSuccess {
			t.Fatalf("%v: code %d: %s", args, code, stderr)
		}
		return decodePlan(t, stdout)
	}

	code, stdout, stderr := runHermetic(t, "update", "serde", "--all", "--version", "1.0.5", "--project", root, "--dry-run", "--format", "json")
	if got := neededText(decodePlan(t, stdout).AlsoUpdates); code != ExitSuccess || got != "serde 1.0.0 > 1.0.5 pinned" || !strings.Contains(stderr, "pass --include-pinned") {
		t.Errorf("--all: code %d, lists %q: %s", code, got, stderr)
	}
	doc := run("update", "serde", "--all", "--version", "1.0.5", "--include-pinned")
	if got := summary(doc); doc.Skipped != 0 || !strings.Contains(got, "pinned/Cargo.toml update version serde 1.0.5") {
		t.Errorf("--include-pinned: skipped %d, plan %q", doc.Skipped, got)
	}
	// Named with --file, the pin is refused, as NuGet's [1.0.0] is.
	code, stdout, stderr = runHermetic(t, "update", "serde", "--file", "pinned/Cargo.toml", "--version", "1.0.5", "--project", root, "--format", "json")
	if code != ExitRefused || !strings.Contains(stderr, `serde is pinned at "=1.0.0"`) || !strings.Contains(stderr, "pass --include-pinned") {
		t.Errorf("--file: code %d, stderr %q", code, stderr)
	}
	if refused := decodePlan(t, stdout); refused.Status != "refused" || len(refused.Changes) != 0 {
		t.Errorf("--file: status %q, changes %+v", refused.Status, refused.Changes)
	}
	if code, _, stderr := runHermetic(t, "update", "serde", "--file", "pinned/Cargo.toml", "--project", root, "--format", "json"); code != ExitRefused {
		t.Errorf("--file without --version: code %d, stderr %q", code, stderr)
	}
	doc = run("update", "serde", "--file", "pinned/Cargo.toml", "--version", "1.0.5", "--include-pinned")
	if got := summary(doc); got != "pinned/Cargo.toml update version serde 1.0.5" {
		t.Errorf("--file --include-pinned: plan %q", got)
	}

	doc = run("update", "--all")
	if got := summary(doc); strings.Contains(got, "pinned/Cargo.toml update") || !strings.Contains(got, "free/Cargo.toml update version serde 1.0.5") || !strings.Contains(strings.Join(doc.Warnings, "\n"), "1 outdated exact pin(s) left unchanged") {
		t.Errorf("without a package: plan %q, warnings %v", got, doc.Warnings)
	}
	if data, err := os.ReadFile(pinned); err != nil || !strings.Contains(string(data), `serde = "=1.0.0"`) {
		t.Errorf("a dry run wrote %s: %s", pinned, data)
	}
}

// update writes package-lock.json itself when the registry gives what npm
// would write: a move inside the range changes the lockfile alone, and the
// lockfile is not behind.
func TestUpdateWritesPackageLockItself(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	dist := func(v string) string {
		return `{"name":"left-pad","version":"` + v + `","dist":{"tarball":"http://registry.test/left-pad/-/left-pad-` + v + `.tgz","integrity":"sha512-` + v + `"}}`
	}
	srv, _ := npmRegistry(t, map[string]string{
		"left-pad": `{"name":"left-pad","dist-tags":{"latest":"1.3.0"},"versions":{"1.0.0":` + dist("1.0.0") + `,"1.3.0":` + dist("1.3.0") + `}}`,
	})
	t.Setenv("npm_config_registry", srv.URL+"/")
	root := npmLockedWorkspace(t, "left-pad")
	code, stdout, stderr := runHermetic(t, "update", "left-pad", "--project", root, "--file", "web/package.json", "--version", "1.3.0", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("code %d: %s", code, stderr)
	}
	plan := decodePlan(t, stdout)
	if got := planSummary(plan); got != "package-lock.json update lockfile left-pad 1.3.0" {
		t.Errorf("plan %q", got)
	}
	if len(plan.LockfilesBehind) != 0 || strings.Contains(stderr, "inside the declared range") {
		t.Errorf("lockfiles behind %+v; stderr %s", plan.LockfilesBehind, stderr)
	}
	lock, _ := os.ReadFile(filepath.Join(root, "web", "package-lock.json"))
	if !strings.Contains(string(lock), `"version": "1.3.0"`) || !strings.Contains(string(lock), "left-pad-1.3.0.tgz") {
		t.Errorf("package-lock.json:\n%s", lock)
	}
	if manifest, _ := os.ReadFile(filepath.Join(root, "web", "package.json")); !strings.Contains(string(manifest), `"left-pad": "^1.0.0"`) {
		t.Errorf("package.json changed:\n%s", manifest)
	}
}
