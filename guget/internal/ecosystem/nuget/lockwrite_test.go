package nuget

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/edit"
)

// isolate keeps the user's NuGet configuration and packages out of a test.
func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData"))
	t.Setenv("DOTNET_CLI_HOME", home)
	t.Setenv("NUGET_COMMON_APPLICATION_DATA", t.TempDir())
	packages := t.TempDir()
	t.Setenv("NUGET_PACKAGES", packages)
	return packages
}

// TestWriteLockScenarios writes each scenario's lock file after its edit
// and compares it with what dotnet restore wrote
// (TestRecordLockScenariosWithDotnet).
func TestWriteLockScenarios(t *testing.T) {
	for _, sc := range lockScenarios {
		t.Run(sc.name, func(t *testing.T) {
			isolate(t)
			feed := serveFeed(t, sc.packages)
			dir := t.TempDir()
			writeWorkspace(t, dir, sc, feed, false)
			for _, lockfile := range sc.lockFiles() {
				data, err := os.ReadFile(recorded(sc, lockfile, 0))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, lockfile), data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			changes := scenarioChanges(t, dir, sc)
			adapter := New(Options{})
			var files []string
			for name := range sc.files {
				if strings.HasSuffix(name, "proj") {
					files = append(files, filepath.Join(dir, filepath.FromSlash(name)))
				}
			}
			if _, warnings := adapter.Load(dir, files); len(warnings) > 0 {
				t.Logf("warnings: %v", warnings)
			}
			for _, lockfile := range sc.lockFiles() {
				path := filepath.Join(dir, filepath.FromSlash(lockfile))
				change, held, ok, why, err := adapter.WriteLock(context.Background(), path, changes, nil)
				if err != nil {
					t.Fatalf("%s: %v", lockfile, err)
				}
				if len(held) > 0 {
					t.Errorf("%s: held %v", lockfile, held)
				}
				if sc.fails && sc.left[lockfile] == "" {
					t.Fatalf("%s: restore fails after the edit; the scenario must say why guget leaves it", lockfile)
				}
				if left := sc.left[lockfile]; left != "" {
					if ok || why != left {
						t.Errorf("%s: ok=%v why=%q, want left to restore: %q", lockfile, ok, why, left)
					}
					continue
				}
				if !ok {
					t.Errorf("%s: left to restore: %s", lockfile, why)
					continue
				}
				want, err := os.ReadFile(recorded(sc, lockfile, 1))
				if err != nil {
					t.Fatal(err)
				}
				if runtime.GOOS == "windows" {
					want = []byte(strings.ReplaceAll(string(want), "\n", "\r\n"))
				}
				got, _ := os.ReadFile(path)
				if change.Path != "" {
					got = change.After
				}
				if string(got) != string(want) {
					t.Errorf("%s differs from restore's\n--- guget\n%s\n--- restore\n%s", lockfile, got, want)
				}
			}
		})
	}
}

// scenarioChanges are sc's edits as changes to the workspace in dir.
func scenarioChanges(t *testing.T, dir string, sc lockScenario) []edit.Change {
	t.Helper()
	var changes []edit.Change
	for name, body := range sc.after {
		path := filepath.Join(dir, filepath.FromSlash(name))
		before, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if body == "" {
			changes = append(changes, edit.Change{Path: path, Before: before, Delete: true})
			continue
		}
		change, err := edit.NewChange(path, before, []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		changes = append(changes, change)
	}
	return changes
}

// WriteLock never creates a lock file.
func TestWriteLockNeverCreates(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "app", "packages.lock.json")
	change, _, ok, why, err := New(Options{}).WriteLock(context.Background(), path, nil, nil)
	if err != nil || ok || why != "" || change.Path != "" {
		t.Fatalf("WriteLock on a missing lock file = %+v, %v, %q, %v; want nothing", change, ok, why, err)
	}
}

// TestWriteLockRefuses leaves lock files guget does not write as restore
// does to restore, saying why, and changes nothing.
func TestWriteLockRefuses(t *testing.T) {
	base := lockScenarios[0] // in-range
	lock0, err := os.ReadFile(recorded(base, "app/packages.lock.json", 0))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name    string
		lock    string
		project string
		want    string
	}{
		{"runtime section", strings.Replace(string(lock0), `"net11.0": {`, `"net11.0": {}, "net11.0/linux-x64": {`, 1), "", "runtime identifiers are left to restore"},
		{"runtime identifier", "", projectWith("net11.0", "    <RuntimeIdentifier>linux-x64</RuntimeIdentifier>\n", ref("Acme.A", "[1.0.0, 2.0.0)")), "runtime identifiers are left to restore"},
		{"stale", strings.Replace(string(lock0), `"resolved": "1.0.0",`, `"resolved": "1.0.1",`, 1), "", "it is not what guget resolves for the project"},
		{"version 3", strings.Replace(string(lock0), `"version": 1`, `"version": 3`, 1), "", "its format is not covered"},
		{"frameworks", "", project("net8.0", ref("Acme.A", "[1.0.0, 2.0.0)")), "the project's target frameworks changed"},
		{"lock file off", "", projectWith("net11.0", "    <RestorePackagesWithLockFile>false</RestorePackagesWithLockFile>\n", ref("Acme.A", "[1.0.0, 2.0.0)")), "RestorePackagesWithLockFile is false (NU1005)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			isolate(t)
			feed := serveFeed(t, base.packages)
			dir := t.TempDir()
			sc := base
			if c.project != "" {
				sc.files = map[string]string{"app/app.csproj": c.project}
			}
			writeWorkspace(t, dir, sc, feed, false)
			lock := c.lock
			if lock == "" {
				lock = string(lock0)
			}
			path := filepath.Join(dir, "app", "packages.lock.json")
			if err := os.WriteFile(path, []byte(lock), 0o644); err != nil {
				t.Fatal(err)
			}
			adapter := New(Options{})
			adapter.Load(dir, []string{filepath.Join(dir, "app", "app.csproj")})
			change, _, ok, why, err := adapter.WriteLock(context.Background(), path, scenarioChanges(t, dir, base), nil)
			if err != nil || ok || why != c.want || change.Path != "" {
				t.Fatalf("WriteLock = %v, %q, %v, change %q; want left to restore: %q", ok, why, err, change.Path, c.want)
			}
		})
	}
}
