package nuget

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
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
	fakeDotnet(t, filepath.Join("testdata", "lockwrite", "dotnet"))
	// Restore ran where .NET Framework reference assemblies are missing.
	saved := referenceAssembliesFound
	referenceAssembliesFound = func(string) (bool, string) { return false, "" }
	t.Cleanup(func() { referenceAssembliesFound = saved })
	return packages
}

// fakeDotnet makes a copy of root the dotnet restore runs from: SDK
// folders with their pruning data only, as
// TestRecordLockScenariosWithDotnet copies them from the oracle's SDK,
// each with the dotnet.dll that marks an installed SDK.
func fakeDotnet(t *testing.T, root string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(root)); err != nil {
		t.Fatal(err)
	}
	sdks, _ := os.ReadDir(filepath.Join(dir, "sdk"))
	for _, sdk := range sdks {
		if err := os.WriteFile(filepath.Join(dir, "sdk", sdk.Name(), "dotnet.dll"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	saved := dotnetRoot
	dotnetRoot = func() (string, error) { return dir, nil }
	t.Cleanup(func() { dotnetRoot = saved })
}

// TestWriteLockScenarios writes each scenario's lock file after its edit
// and compares it with what dotnet restore wrote
// (TestRecordLockScenariosWithDotnet).
func TestWriteLockScenarios(t *testing.T) {
	for _, sc := range lockScenarios {
		t.Run(sc.name, func(t *testing.T) {
			isolate(t)
			feed := serveFeed(t, sc.packages)
			feed.publish(sc.published)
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
				if sc.assets {
					data, err := os.ReadFile(recordedAssets(sc, lockfile))
					if err != nil {
						t.Fatal(err)
					}
					obj := filepath.Join(dir, filepath.Dir(lockfile), "obj")
					if err := os.MkdirAll(obj, 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(obj, "project.assets.json"), data, 0o644); err != nil {
						t.Fatal(err)
					}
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
				log := captureLog(t)
				change, held, ok, why, err := adapter.WriteLock(context.Background(), path, changes, nil)
				if got := oldEntriesLogged(log.String()); got != sc.log[lockfile] {
					t.Errorf("%s: logged old entries %q, want %q", lockfile, got, sc.log[lockfile])
				}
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
				// A lock file restore keeps stays as it was, line endings
				// included.
				kept, err := os.ReadFile(recorded(sc, lockfile, 0))
				if err != nil {
					t.Fatal(err)
				}
				if runtime.GOOS == "windows" && string(kept) != string(want) {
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

// captureLog returns what is logged from here to the end of t.
func captureLog(t *testing.T) *strings.Builder {
	saved := logging.Current()
	t.Cleanup(func() { logging.Restore(saved) })
	log := &strings.Builder{}
	logging.SetOutput(log)
	logging.SetLevel(logging.LevelInfo)
	logging.SetColor(false)
	return log
}

// oldEntriesLogged are the packages log says old lock file entries gave way
// for.
func oldEntriesLogged(log string) string {
	_, names, _ := strings.Cut(log, "old entries removed to resolve: ")
	names, _, _ = strings.Cut(names, "\n")
	return names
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
		// scenario, when set, is the scenario the case starts from in
		// place of in-range, with its lock files and edit.
		scenario string
		after    string
		noDotnet bool
	}{
		{name: "prune item", project: project("net11.0", ref("Acme.A", "[1.0.0, 2.0.0)"), `<PrunePackageReference Include="Acme.B" Version="1.0.0" />`), want: "PrunePackageReference items are left to restore"},
		{name: "assumed empty", project: project("net11.0", ref("Acme.A", "[1.0.0, 2.0.0)"), `<PackageReference Include="Acme.Core" Version="1.0.0" Condition="'$(IsTestProject)' != 'true'" />`), want: "it is not what guget resolves for the project with $(IsTestProject) empty"},
		{name: "reference assemblies root", scenario: "netfx-implicit", project: projectWith("net48", "    <TargetFrameworkRootPath>/opt/ref</TargetFrameworkRootPath>\n", ref("Acme.A", "1.0.0")), after: projectWith("net48", "    <TargetFrameworkRootPath>/opt/ref</TargetFrameworkRootPath>\n", ref("Acme.A", "1.1.0")), want: "TargetFrameworkRootPath is left to restore"},
		{name: "wildcard project reference", project: project("net11.0", ref("Acme.A", "[1.0.0, 2.0.0)"), pref("../*/lib.csproj")), want: "a ProjectReference needs MSBuild evaluation"},
		{name: "floating central off", scenario: "floating-central", project: project("net11.0", cref("Float.Minor"), cref("Float.Pre"), cref("Acme.A")), want: "Float.Minor: NU1011: floating central versions need CentralPackageFloatingVersionsEnabled=true"},
		{name: "floating pinned", scenario: "floating-central", project: projectWith("net11.0", "    <CentralPackageFloatingVersionsEnabled>true</CentralPackageFloatingVersionsEnabled>\n    <CentralPackageTransitivePinningEnabled>true</CentralPackageTransitivePinningEnabled>\n", cref("Float.Minor"), cref("Float.Pre"), cref("Acme.A")), want: "floating central versions with transitive pinning are left to restore"},
		{name: "no dotnet", scenario: "pruning", noDotnet: true, want: "package pruning in net11.0: no dotnet is on PATH"},
		{name: "windows desktop", scenario: "pruning", project: projectWith("net11.0", wpf, ref("Acme.A", "1.0.0")), after: projectWith("net11.0", wpf, ref("Acme.A", "1.0.0"), ref("Acme.Sys", "1.0.0")), want: "package pruning in net11.0: UseWPF is left to restore"},
		{"runtime section", strings.Replace(string(lock0), `"net11.0": {`, `"net11.0": {}, "net11.0/linux-x64": {`, 1), "", "runtime identifiers are left to restore", "", "", false},
		{"runtime identifier", "", projectWith("net11.0", "    <RuntimeIdentifier>linux-x64</RuntimeIdentifier>\n", ref("Acme.A", "[1.0.0, 2.0.0)")), "runtime identifiers are left to restore", "", "", false},
		{"another version of a request", strings.Replace(string(lock0), `"resolved": "1.0.0",`, `"resolved": "1.0.1",`, 1), "", "it is not what guget resolves for the project", "", "", false},
		{"only a transitive entry differs", strings.Replace(string(lock0), `"net11.0": {`, `"net11.0": {
      "Acme.Gone": {
        "type": "Transitive",
        "resolved": "1.0.0",
        "contentHash": "x"
      },`, 1), "", "it is not what guget resolves for the project", "", "", false},
		{"a reference the SDK may add", strings.Replace(string(lock0), `"net11.0": {`, `"net11.0": {
      "Microsoft.NET.ILLink.Tasks": {
        "type": "Direct",
        "requested": "[11.0.0, )",
        "resolved": "11.0.0",
        "contentHash": "x"
      },`, 1), "", "it is not what guget resolves for the project", "", "", false},
		{"version 3", strings.Replace(string(lock0), `"version": 1`, `"version": 3`, 1), "", "its format is not covered", "", "", false},
		{"frameworks", "", project("net8.0", ref("Acme.A", "[1.0.0, 2.0.0)")), "the project's target frameworks changed", "", "", false},
		{"lock file off", "", projectWith("net11.0", "    <RestorePackagesWithLockFile>false</RestorePackagesWithLockFile>\n", ref("Acme.A", "[1.0.0, 2.0.0)")), "RestorePackagesWithLockFile is false (NU1005)", "", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			isolate(t)
			sc := base
			lock := c.lock
			if lock == "" {
				lock = string(lock0)
			}
			if c.scenario != "" {
				for _, named := range lockScenarios {
					if named.name == c.scenario {
						sc = named
					}
				}
				data, err := os.ReadFile(recorded(sc, "app/packages.lock.json", 0))
				if err != nil {
					t.Fatal(err)
				}
				lock = string(data)
			}
			if c.noDotnet {
				dotnetRoot = func() (string, error) { return "", os.ErrNotExist }
			}
			feed := serveFeed(t, sc.packages)
			dir := t.TempDir()
			if c.project != "" {
				files := map[string]string{}
				for name, body := range sc.files {
					files[name] = body
				}
				files["app/app.csproj"] = c.project
				sc.files = files
			}
			if c.after != "" {
				sc.after = map[string]string{"app/app.csproj": c.after}
			}
			writeWorkspace(t, dir, sc, feed, false)
			path := filepath.Join(dir, "app", "packages.lock.json")
			if err := os.WriteFile(path, []byte(lock), 0o644); err != nil {
				t.Fatal(err)
			}
			adapter := New(Options{})
			adapter.Load(dir, []string{filepath.Join(dir, "app", "app.csproj")})
			change, _, ok, why, err := adapter.WriteLock(context.Background(), path, scenarioChanges(t, dir, sc), nil)
			if err != nil || ok || why != c.want || change.Path != "" {
				t.Fatalf("WriteLock = %v, %q, %v, change %q; want left to restore: %q", ok, why, err, change.Path, c.want)
			}
		})
	}
}

const wpf = "    <UseWPF>true</UseWPF>\n"
