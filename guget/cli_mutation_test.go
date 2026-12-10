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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
// package.json. A version outside the range asks no registry, and a
// registry that fails leaves the manifest edit with a warning.
func TestUpdateVersionMakesNpmsOwnMoveInTheLockfile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	srv, asked := npmRegistry(t, map[string]string{
		"left-pad": `{"name":"left-pad","dist-tags":{"latest":"1.3.0"},"versions":{"1.0.0":{},"1.2.0":{},"1.3.0":{}}}`,
		"broken":   "",
	})
	t.Setenv("npm_config_registry", srv.URL+"/")
	root := npmLockedWorkspace(t, "broken", "left-pad")
	plan := func(name, version string) (string, string) {
		t.Helper()
		code, stdout, stderr := runHermetic(t, "update", name, "--project", root, "--file", "web/package.json", "--version", version, "--dry-run", "--format", "json")
		if code != ExitSuccess {
			t.Fatalf("%s %s: code %d: %s", name, version, code, stderr)
		}
		return planSummary(decodePlan(t, stdout)), stderr
	}

	if got, _ := plan("left-pad", "1.3.0"); got != "package-lock.json update lockfile left-pad 1.3.0" {
		t.Errorf("npm's pick: plan %q", got)
	}
	// A manifest edit changes package.json alone.
	if got, _ := plan("left-pad", "1.2.0"); got != "package.json update version left-pad 1.2.0" {
		t.Errorf("below npm's pick: plan %q", got)
	}
	before := atomic.LoadInt32(asked)
	if got, _ := plan("left-pad", "2.0.0"); got != "package.json update version left-pad 2.0.0" || atomic.LoadInt32(asked) != before {
		t.Errorf("past the range: plan %q, %d more registry requests", got, atomic.LoadInt32(asked)-before)
	}
	if got, stderr := plan("broken", "1.3.0"); got != "package.json update version broken 1.3.0" || !strings.Contains(stderr, "the manifest is edited instead") {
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

// The pin rule holds in every ecosystem: --all and update without a
// package leave exact pins (Cargo's =1.0.0) where they are and list or
// count them, a pin named with --file is refused with exit 4, as NuGet's
// is, and --include-pinned moves them keeping their form.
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

	doc := run("update", "serde", "--all", "--version", "1.0.5")
	if got := summary(doc); doc.Skipped != 1 || !strings.Contains(got, "free/Cargo.toml update version serde 1.0.5") || !strings.Contains(got, "pinned/Cargo.toml skip (pinned) serde =1.0.0") {
		t.Errorf("--all: skipped %d, plan %q", doc.Skipped, got)
	}
	doc = run("update", "serde", "--all", "--version", "1.0.5", "--include-pinned")
	if got := summary(doc); doc.Skipped != 0 || !strings.Contains(got, "pinned/Cargo.toml update version serde 1.0.5") {
		t.Errorf("--include-pinned: skipped %d, plan %q", doc.Skipped, got)
	}
	// Named with --file, the pin is refused, as NuGet's [1.0.0] is.
	code, stdout, stderr := runHermetic(t, "update", "serde", "--file", "pinned/Cargo.toml", "--version", "1.0.5", "--project", root, "--format", "json")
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
