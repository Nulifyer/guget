package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
)

// add, update, and remove bring the lockfile of each manifest they edit
// along, lockfile only and with no install scripts, as the TUI's edits do;
// --restore runs the full restore instead, and a dry run runs nothing. npm
// is the recording fake on PATH: nothing real runs.

// lockfileEdits are an add, an update past the declared range, and a
// removal in mixedWorkspace's web project, each one manifest edit.
var lockfileEdits = []struct {
	verb    string
	args    []string
	pkg     string
	version string
}{
	{"add", []string{"add", "is-odd", "--file", "web/package.json", "--version", "3.0.1"}, "is-odd", "3.0.1"},
	// shared's "~1.0.0" is a hold: going past it takes --include-pinned.
	{"update", []string{"update", "shared", "--file", "web/package.json", "--version", "1.2.0", "--include-pinned"}, "shared", "1.2.0"},
	{"remove", []string{"remove", "left-pad", "--file", "web/package.json"}, "left-pad", ""},
}

// lockfileEditWorkspace is mixedWorkspace with npm recording on PATH.
func lockfileEditWorkspace(t *testing.T) (root, calls string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, npmManager)
	root = mixedWorkspace(t)
	calls = filepath.Join(t.TempDir(), "calls")
	installFakeTool(t, "npm", "record")
	t.Setenv("GUGET_FAKE_TOOL_LOG", calls)
	return root, calls
}

func TestCLIEditsUpdateTheLockfileOnce(t *testing.T) {
	for _, c := range lockfileEdits {
		t.Run(c.verb, func(t *testing.T) {
			root, calls := lockfileEditWorkspace(t)
			lockfile := filepath.Join(root, "web", "package-lock.json")
			code, stdout, stderr := runHermetic(t, append(c.args, "--project", root, "--format", "json")...)
			if code != ExitSuccess {
				t.Fatalf("code %d: %s", code, stderr)
			}
			if runs := runsIn(t, calls); strings.Join(runs, "\n") != "web: "+refreshTail {
				t.Fatalf("npm ran %q", runs)
			}
			doc := decodePlan(t, stdout)
			want := nuget.PlanRow{Operation: lockfileRefreshOperation, Package: c.pkg, Version: c.version, Path: lockfile}
			if !slices.Contains(doc.Changes, want) {
				t.Errorf("changes %+v lack %+v", doc.Changes, want)
			}
			if doc.Status != "changed" || !slices.Contains(doc.Changed, lockfile) || doc.Restore != "not-requested" {
				t.Errorf("status %q, changed %q, restore %q", doc.Status, doc.Changed, doc.Restore)
			}
			if !strings.Contains(stderr, "guget: updating package-lock.json: "+refreshTail) {
				t.Errorf("stderr does not name the command:\n%s", stderr)
			}
		})
	}
}

func TestCLIEditDryRunListsTheLockfileUpdateAndRunsNothing(t *testing.T) {
	for _, c := range lockfileEdits {
		t.Run(c.verb, func(t *testing.T) {
			root, calls := lockfileEditWorkspace(t)
			manifest := filepath.Join(root, "web", "package.json")
			before := readFile(t, manifest)
			code, stdout, stderr := runHermetic(t, append(c.args, "--project", root, "--dry-run", "--format", "json")...)
			if code != ExitSuccess {
				t.Fatalf("code %d: %s", code, stderr)
			}
			if runs := runsIn(t, calls); len(runs) > 0 {
				t.Fatalf("a dry run ran %q", runs)
			}
			doc := decodePlan(t, stdout)
			want := nuget.PlanRow{Operation: lockfileRefreshOperation, Package: c.pkg, Version: c.version, Path: filepath.Join(root, "web", "package-lock.json")}
			if len(doc.Changes) != 2 || doc.Changes[1] != want {
				t.Errorf("changes %+v, want the edit, then %+v", doc.Changes, want)
			}
			if len(doc.Changed) != 0 || readFile(t, manifest) != before {
				t.Errorf("a dry run changed %q", doc.Changed)
			}
		})
	}
}

func TestCLIEditWithRestoreInstallsInsteadOfTheLockfileUpdate(t *testing.T) {
	for _, c := range lockfileEdits {
		t.Run(c.verb, func(t *testing.T) {
			root, calls := lockfileEditWorkspace(t)
			code, stdout, stderr := runHermetic(t, append(c.args, "--project", root, "--restore", "--format", "json")...)
			if code != ExitSuccess {
				t.Fatalf("code %d: %s", code, stderr)
			}
			if runs := runsIn(t, calls); strings.Join(runs, "\n") != "web: npm install --no-audit --no-fund" {
				t.Fatalf("npm ran %q", runs)
			}
			doc := decodePlan(t, stdout)
			if doc.Restore != "succeeded" || slices.ContainsFunc(doc.Changes, func(row nuget.PlanRow) bool { return row.Operation == lockfileRefreshOperation }) {
				t.Errorf("restore %q, changes %+v", doc.Restore, doc.Changes)
			}
			if strings.Contains(stderr, "brings package-lock.json along") {
				t.Errorf("--restore still gets the hint:\n%s", stderr)
			}
		})
	}
}

// A lockfile update that fails after the edit keeps the edit, exits 6 as a
// failed lockfile move does, and says the lockfile is behind and how to
// bring it along.
func TestCLIEditKeepsTheEditWhenTheLockfileUpdateFails(t *testing.T) {
	for _, c := range lockfileEdits {
		t.Run(c.verb, func(t *testing.T) {
			root, calls := lockfileEditWorkspace(t)
			t.Setenv("GUGET_FAKE_TOOL_FAIL", "web")
			manifest := filepath.Join(root, "web", "package.json")
			before := readFile(t, manifest)
			code, stdout, stderr := runHermetic(t, append(c.args, "--project", root, "--format", "json")...)
			if code != ExitRestore {
				t.Fatalf("code %d, want %d: %s", code, ExitRestore, stderr)
			}
			if runs := runsIn(t, calls); len(runs) != 1 {
				t.Fatalf("npm ran %q", runs)
			}
			if readFile(t, manifest) == before {
				t.Error("the edit was not kept")
			}
			doc := decodePlan(t, stdout)
			want := "the edit is saved, but web/package-lock.json is behind it: " + refreshTail + " failed; run it again in web, or restore with guget restore --file web/package.json"
			if doc.Status != "failed" || doc.Error == nil || filepath.ToSlash(*doc.Error) != want {
				t.Errorf("status %q, error %v; want %q", doc.Status, doc.Error, want)
			}
			if !slices.Contains(doc.Changed, manifest) || slices.Contains(doc.Changed, filepath.Join(root, "web", "package-lock.json")) {
				t.Errorf("changed %q", doc.Changed)
			}
			if !strings.Contains(stderr, "guget: the edit is saved, but") {
				t.Errorf("stderr:\n%s", stderr)
			}
		})
	}
}
